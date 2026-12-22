package main

import (
	"context"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
)

const snapshotGateFunction = "expim_test_snapshot_gate"

type snapshotGate struct {
	blockAt     int64
	calls       atomic.Int64
	entered     chan struct{}
	enteredOnce sync.Once
	release     chan struct{}
	releaseOnce sync.Once
}

func (g *snapshotGate) unblock() {
	g.releaseOnce.Do(func() { close(g.release) })
}

var (
	snapshotGateRegisterOnce sync.Once
	snapshotGateRegisterErr  error
	snapshotGateMu           sync.RWMutex
	snapshotGateCurrent      *snapshotGate
)

// installReceiptGate подменяет receipts представлением, которое вызывает
// тестовую SQL-функцию. На вызове blockAt функция сообщает о входе в чтение и
// ждёт разрешения продолжить. Это детерминированная точка остановки чтения,
// а не гонка по таймеру.
func installReceiptGate(t *testing.T, dbPath string, blockAt int64) *snapshotGate {
	t.Helper()
	g := &snapshotGate{
		blockAt: blockAt,
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	snapshotGateRegisterOnce.Do(func() {
		snapshotGateRegisterErr = sqlite.RegisterScalarFunction(snapshotGateFunction, 0,
			func(_ *sqlite.FunctionContext, _ []driver.Value) (driver.Value, error) {
				snapshotGateMu.RLock()
				gate := snapshotGateCurrent
				snapshotGateMu.RUnlock()
				if gate == nil || gate.calls.Add(1) < gate.blockAt {
					return int64(0), nil
				}
				gate.enteredOnce.Do(func() { close(gate.entered) })
				<-gate.release
				return int64(0), nil
			})
	})
	if snapshotGateRegisterErr != nil {
		t.Fatalf("RegisterScalarFunction: %v", snapshotGateRegisterErr)
	}
	snapshotGateMu.Lock()
	snapshotGateCurrent = g
	snapshotGateMu.Unlock()
	t.Cleanup(func() {
		g.unblock()
		snapshotGateMu.Lock()
		if snapshotGateCurrent == g {
			snapshotGateCurrent = nil
		}
		snapshotGateMu.Unlock()
	})

	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec("ALTER TABLE receipts RENAME TO receipts_base"); err != nil {
		t.Fatalf("RENAME receipts: %v", err)
	}
	if _, err := db.Exec("CREATE VIEW receipts AS SELECT id + " + snapshotGateFunction + "() AS id, date, product_id, qty, unit_cost FROM receipts_base"); err != nil {
		t.Fatalf("CREATE VIEW receipts: %v", err)
	}
	return g
}

// installReceiptDateGate добавляет вызов барьера в вычисление даты
// поступлений. DateBounds читает только date, поэтому выражение в id из
// installReceiptGate оптимизатор может не вычислять.
func installReceiptDateGate(t *testing.T, dbPath string) {
	t.Helper()
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB date gate: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec("DROP VIEW receipts"); err != nil {
		t.Fatalf("DROP VIEW receipts: %v", err)
	}
	if _, err := db.Exec("CREATE VIEW receipts AS SELECT id, substr(date || " + snapshotGateFunction + "(), 1, 10) AS date, product_id, qty, unit_cost FROM receipts_base"); err != nil {
		t.Fatalf("CREATE VIEW receipts с барьером даты: %v", err)
	}
}

func awaitGateEntered(t *testing.T, gate *snapshotGate) {
	t.Helper()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("чтение не дошло до установленной точки остановки")
	}
}

// awaitWriterPending подтверждает через отдельное соединение, что COMMIT
// писателя уже ждёт блокировку читателя. Только после этого тест отпускает
// чтение, поэтому порядок снимков не зависит от планировщика goroutine.
func awaitWriterPending(t *testing.T, dbPath string, commitDone <-chan error) {
	t.Helper()
	probe, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB probe: %v", err)
	}
	defer probe.Close()
	if _, err := probe.Exec("PRAGMA busy_timeout = 0"); err != nil {
		t.Fatalf("probe busy_timeout: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var one int
		err := probe.QueryRow("SELECT 1 FROM products LIMIT 1").Scan(&one)
		if err != nil {
			var sqliteErr *sqlite.Error
			if !errors.As(err, &sqliteErr) || sqliteErr.Code() != 5 {
				t.Fatalf("ожидалась SQLITE_BUSY у probe, получено: %v", err)
			}
			return
		}
		select {
		case err := <-commitDone:
			t.Fatalf("писатель завершил COMMIT до блокировки чтением: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("писатель не дошёл до ожидания блокировки читателя")
		}
		time.Sleep(time.Millisecond)
	}
}

func awaitCommit(t *testing.T, commitDone <-chan error) {
	t.Helper()
	select {
	case err := <-commitDone:
		if err != nil {
			t.Fatalf("COMMIT писателя: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("COMMIT писателя не завершился")
	}
}

type reportResult struct {
	report *ReportData
	err    error
}

func awaitReport(t *testing.T, done <-chan reportResult) reportResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("Report не завершился")
		return reportResult{}
	}
}

type pageResult struct {
	page string
	err  error
}

func awaitPage(t *testing.T, done <-chan pageResult) pageResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("buildReportPage не завершился")
		return pageResult{}
	}
}

func TestReportSnapshotIsConsistent(t *testing.T) {
	const start, end = "2026-12-01", "2026-12-08"

	t.Run("ложный дефицит при атомарном снимке", func(t *testing.T) {
		path := newTestDB(t)
		baseline := reportSignature(mustReport(t, path, start, end))
		gate := installReceiptGate(t, path, 1)

		done := make(chan reportResult, 1)
		go func() {
			r, err := Report(path, start, end)
			done <- reportResult{report: r, err: err}
		}()
		awaitGateEntered(t, gate)

		writer, err := openDB(path)
		if err != nil {
			t.Fatalf("openDB writer: %v", err)
		}
		defer writer.Close()
		ctx := context.Background()
		tx, err := writer.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("BeginTx writer: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, "INSERT INTO receipts_base (date, product_id, qty, unit_cost) VALUES (?, ?, ?, ?)", "2026-12-08", 1, 1, 10000); err != nil {
			t.Fatalf("INSERT receipts_base: %v", err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO sales (date, product_id, market, qty, unit_price) VALUES (?, ?, ?, ?, ?)", "2026-12-08", 1, "WB", 2, 20000); err != nil {
			t.Fatalf("INSERT sales: %v", err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO sale_expenses (sale_id, commission, logistics, advertising) VALUES (?, ?, ?, ?)", 4, 0, 0, 0); err != nil {
			t.Fatalf("INSERT sale_expenses: %v", err)
		}
		commitDone := make(chan error, 1)
		go func() { commitDone <- tx.Commit() }()
		awaitWriterPending(t, path, commitDone)

		gate.unblock()
		result := awaitReport(t, done)
		if result.err != nil {
			t.Fatalf("Report вернул ложную ошибку: %v", result.err)
		}
		if got := reportSignature(result.report); got != baseline {
			t.Errorf("Report прочитал не единый снимок:\n%s\nожидался снимок:\n%s", got, baseline)
		}
		awaitCommit(t, commitDone)

		after := mustReport(t, path, start, end)
		if len(after.Receipts) != 4 || len(after.Sales) != 4 {
			t.Fatalf("после COMMIT: receipts=%d sales=%d, ожидалось 4/4", len(after.Receipts), len(after.Sales))
		}
	})

	t.Run("новое поступление не смешивается со старым отчётом", func(t *testing.T) {
		path := newTestDB(t)
		baseline := reportSignature(mustReport(t, path, start, end))
		gate := installReceiptGate(t, path, 1)

		done := make(chan reportResult, 1)
		go func() {
			r, err := Report(path, start, end)
			done <- reportResult{report: r, err: err}
		}()
		awaitGateEntered(t, gate)

		writer, err := openDB(path)
		if err != nil {
			t.Fatalf("openDB writer: %v", err)
		}
		defer writer.Close()
		ctx := context.Background()
		tx, err := writer.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("BeginTx writer: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, "INSERT INTO receipts_base (date, product_id, qty, unit_cost) VALUES (?, ?, ?, ?)", "2026-12-08", 1, 1, 10000); err != nil {
			t.Fatalf("INSERT receipts_base: %v", err)
		}
		commitDone := make(chan error, 1)
		go func() { commitDone <- tx.Commit() }()
		awaitWriterPending(t, path, commitDone)

		gate.unblock()
		result := awaitReport(t, done)
		if result.err != nil {
			t.Fatalf("Report: %v", result.err)
		}
		if got := reportSignature(result.report); got != baseline {
			t.Errorf("Report смешал новое поступление со старым снимком:\n%s\nожидался снимок:\n%s", got, baseline)
		}
		awaitCommit(t, commitDone)

		after := mustReport(t, path, start, end)
		if len(after.Receipts) != 4 || len(after.Sales) != 3 {
			t.Fatalf("после COMMIT: receipts=%d sales=%d, ожидалось 4/3", len(after.Receipts), len(after.Sales))
		}
	})

	t.Run("товары страницы из того же снимка", func(t *testing.T) {
		path := newTestDB(t)
		// Первые три вызова приходятся на FIFO-выборку поступлений, четвёртый —
		// на loadReceipts в конце расчёта отчёта.
		gate := installReceiptGate(t, path, 4)
		s := &server{dbPath: path}

		done := make(chan pageResult, 1)
		go func() {
			page, err := s.buildReportPage(start, end, "", nil)
			done <- pageResult{page: page, err: err}
		}()
		awaitGateEntered(t, gate)

		writer, err := openDB(path)
		if err != nil {
			t.Fatalf("openDB writer: %v", err)
		}
		defer writer.Close()
		ctx := context.Background()
		tx, err := writer.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("BeginTx writer: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, "INSERT INTO products (id, name) VALUES (?, ?)", 3, "Товар В"); err != nil {
			t.Fatalf("INSERT products: %v", err)
		}
		commitDone := make(chan error, 1)
		go func() { commitDone <- tx.Commit() }()
		awaitWriterPending(t, path, commitDone)

		gate.unblock()
		result := awaitPage(t, done)
		if result.err != nil {
			t.Fatalf("buildReportPage: %v", result.err)
		}
		if strings.Contains(result.page, "Товар В") {
			t.Errorf("buildReportPage смешал новый справочник products со старым отчётом")
		}
		awaitCommit(t, commitDone)

		after, err := s.buildReportPage(start, end, "", nil)
		if err != nil {
			t.Fatalf("buildReportPage после COMMIT: %v", err)
		}
		if !strings.Contains(after, "Товар В") {
			t.Errorf("buildReportPage после COMMIT не показал новый товар")
		}
	})
}

// enableWAL переводит тестовую базу в WAL: писатель может зафиксировать
// поступление, пока читатель удерживает старый снимок. Это позволяет
// детерминированно воспроизвести запись после чтения границ периода.
func enableWAL(t *testing.T, dbPath string) {
	t.Helper()
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB WAL: %v", err)
	}
	defer db.Close()
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		t.Fatalf("PRAGMA journal_mode=WAL: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
}

type handlerResult struct {
	status int
	body   string
}

func awaitHandler(t *testing.T, done <-chan handlerResult) handlerResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("GET не завершился")
		return handlerResult{}
	}
}

func pageSection(t *testing.T, body, id string) string {
	t.Helper()
	marker := `<section id="` + id + `">`
	start := strings.Index(body, marker)
	if start < 0 {
		t.Fatalf("в странице нет раздела %q", id)
	}
	rest := body[start:]
	end := strings.Index(rest, "</section>")
	if end < 0 {
		t.Fatalf("в странице не закрыт раздел %q", id)
	}
	return rest[:end]
}

func pagePeriod(t *testing.T, body string) (string, string) {
	t.Helper()
	start := regexp.MustCompile(`name="start" value="([^"]*)"`).FindStringSubmatch(body)
	end := regexp.MustCompile(`name="end" value="([^"]*)"`).FindStringSubmatch(body)
	if start == nil || end == nil {
		t.Fatal("в странице нет полей периода")
	}
	return start[1], end[1]
}

// assertReportPageState проверяет один и тот же период и связанные с ним
// показатели во всех отражениях снимка: полях формы, ссылках и разделах.
func assertReportPageState(t *testing.T, body, start, end string) {
	t.Helper()
	for _, field := range []struct{ name, want string }{{"start", start}, {"end", end}} {
		values := regexp.MustCompile(`name="`+field.name+`" value="([^"]*)"`).FindAllStringSubmatch(body, -1)
		if len(values) == 0 {
			t.Fatalf("в странице нет поля %s", field.name)
		}
		for _, match := range values {
			if match[1] != field.want {
				t.Errorf("поле %s = %q, want %q", field.name, match[1], field.want)
			}
		}
	}
	links := regexp.MustCompile(`href="/\?start=([^&"]+)&amp;end=([^&"]+)&amp;sale_id=\d+"`).FindAllStringSubmatch(body, -1)
	if len(links) == 0 {
		t.Fatal("в странице нет ссылок на детали продаж")
	}
	for _, match := range links {
		if match[1] != start || match[2] != end {
			t.Errorf("ссылка на детали продажи ведёт на период %s..%s, want %s..%s", match[1], match[2], start, end)
		}
	}

	oldProfit, newProfit := "1 610,00 ₽", "1 710,00 ₽"
	oldStock, newStock := "2 800,00 ₽", "3 800,00 ₽"
	summary := pageSection(t, body, "summary")
	receipts := pageSection(t, body, "receipts")
	switch {
	case start == "2026-12-01" && end == "2026-12-07":
		requireContains(t, "сводка старого снимка", summary, oldProfit, oldStock)
		requireNotContains(t, "сводка старого снимка", summary, newProfit, newStock)
		requireNotContains(t, "старый снимок", body, "2026-11-30")
	case start == "2026-11-30" && end == "2026-12-07":
		requireContains(t, "сводка нового снимка", summary, newProfit, newStock)
		requireNotContains(t, "сводка нового снимка", summary, oldProfit, oldStock)
		requireContains(t, "поступления нового снимка", receipts, "<td>2026-11-30</td>", "900,00 ₽")
	default:
		t.Fatalf("неожиданные границы периода: %s..%s", start, end)
	}
}

func TestDefaultPeriodReportSnapshot(t *testing.T) {
	path := newTestDB(t)
	enableWAL(t, path)
	// Первое обращение к receipts — чтение границ периода. Пока читатель
	// стоит на нём, писатель фиксирует поступление 30.11 в WAL.
	gate := installReceiptGate(t, path, 1)
	installReceiptDateGate(t, path)
	handler := newHandler(path)
	done := make(chan handlerResult, 1)
	go func() {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		done <- handlerResult{status: rec.Code, body: rec.Body.String()}
	}()
	awaitGateEntered(t, gate)

	writer, err := openDB(path)
	if err != nil {
		t.Fatalf("openDB writer: %v", err)
	}
	defer writer.Close()
	ctx := context.Background()
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx writer: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO receipts_base (date, product_id, qty, unit_cost) VALUES (?, ?, ?, ?)",
		"2026-11-30", 1, 1, 90000); err != nil {
		t.Fatalf("INSERT receipts_base: %v", err)
	}
	commitDone := make(chan error, 1)
	go func() { commitDone <- tx.Commit() }()
	awaitCommit(t, commitDone)

	gate.unblock()
	result := awaitHandler(t, done)
	if result.status != http.StatusOK {
		t.Fatalf("GET /: status = %d, want 200; body:\n%s", result.status, result.body)
	}
	// Допустим только целиком старый снимок, снятый до COMMIT, или
	// целиком новый — с границами 30.11 и видимым поступлением.
	firstStart, firstEnd := pagePeriod(t, result.body)
	assertReportPageState(t, result.body, firstStart, firstEnd)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("повторный GET /: status = %d, want 200; body:\n%s", rec.Code, rec.Body.String())
	}
	assertReportPageState(t, rec.Body.String(), "2026-11-30", "2026-12-07")
}
