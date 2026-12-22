package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

//go:embed seed.sql
var seedSQL string

//go:embed report.sql
var reportSQL string

const (
	sqliteDriver = "sqlite"
	marketOzon   = "Ozon"
	marketWB     = "WB"
)

var isoDateRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// ValidationError — ошибка входных данных или нехватки товара, которую можно
// показать пользователю.
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

func invalid(format string, args ...any) error {
	return &ValidationError{Message: fmt.Sprintf(format, args...)}
}

// Product — товар из справочника products.
type Product struct {
	ID   int64
	Name string
}

// Receipt — поступление товара.
type Receipt struct {
	ID        int64
	Date      string
	ProductID int64
	Qty       int64
	UnitCost  int64
}

// Allocation — списание FIFO-партии на продажу.
type Allocation struct {
	ReceiptID int64
	Date      string
	Qty       int64
	UnitCost  int64
}

// Sale — продажа с расчётной выручкой, себестоимостью и списаниями FIFO.
type Sale struct {
	ID          int64
	Date        string
	ProductID   int64
	Market      string
	Qty         int64
	UnitPrice   int64
	Revenue     *big.Int
	Cogs        *big.Int
	Commission  int64
	Logistics   int64
	Advertising int64
	Allocations []Allocation
}

// Finance — денежные показатели в копейках. Производные суммы хранятся в
// math/big, чтобы не терять точность и не переполнять int64.
type Finance struct {
	Revenue *big.Int
	Cogs    *big.Int
	Fees    *big.Int
	Costs   *big.Int
	Profit  *big.Int
}

// Stock — остаток товара на конец периода: количество и стоимость.
type Stock struct {
	Qty   *big.Int
	Value *big.Int
}

// ReportData — всё, что нужно странице отчёта.
type ReportData struct {
	Total     Finance
	ByProduct map[int64]Finance
	ByMarket  map[string]Finance
	Stock     map[int64]Stock
	Receipts  []Receipt
	Sales     []Sale
}

func validCalendarDate(value string) bool {
	t, err := time.Parse("2006-01-02", value)
	return err == nil && t.Year() >= 1 && t.Year() <= 9999
}

func validateDate(value, label string) error {
	if !isoDateRe.MatchString(value) {
		return invalid("%s: ожидается дата YYYY-MM-DD", label)
	}
	if !validCalendarDate(value) {
		return invalid("%s: неверная календарная дата", label)
	}
	return nil
}

// openDB открывает соединение с SQLite. Параметры DSN применяются к каждому
// новому соединению: внешние ключи включены, транзакции начинаются как
// BEGIN IMMEDIATE.
func openDB(dbPath string) (*sql.DB, error) {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: absPath}
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Set("_txlock", "immediate")
	u.RawQuery = q.Encode()
	db, err := sql.Open(sqliteDriver, u.String())
	if err != nil {
		return nil, err
	}
	// Одно соединение на *sql.DB: тот же эффект, что BEGIN IMMEDIATE сериализует
	// записи, и PRAGMA действует на единственном соединении.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

// splitStatements делит SQL-скрипт на отдельные инструкции. Драйвер modernc
// исполняет за один вызов только одну инструкцию, поэтому schema.sql и
// seed.sql выполняются по частям. Точки с запятой внутри строк, идентификаторов
// и комментариев не считаются разделителями.
func splitStatements(script string) []string {
	var statements []string
	start := 0
	i := 0
	for i < len(script) {
		switch script[i] {
		case '\'', '"', '`':
			quote := script[i]
			i++
			for i < len(script) {
				if script[i] == quote {
					if i+1 < len(script) && script[i+1] == quote {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case '[':
			i++
			for i < len(script) && script[i] != ']' {
				i++
			}
			if i < len(script) {
				i++
			}
		case '-':
			if i+1 < len(script) && script[i+1] == '-' {
				i += 2
				for i < len(script) && script[i] != '\n' {
					i++
				}
			} else {
				i++
			}
		case '/':
			if i+1 < len(script) && script[i+1] == '*' {
				i += 2
				for i+1 < len(script) && !(script[i] == '*' && script[i+1] == '/') {
					i++
				}
				if i+1 < len(script) {
					i += 2
				} else {
					i = len(script)
				}
			} else {
				i++
			}
		case ';':
			if stmt := strings.TrimSpace(script[start:i]); stmt != "" {
				statements = append(statements, stmt)
			}
			i++
			start = i
		default:
			i++
		}
	}
	if stmt := strings.TrimSpace(script[start:]); stmt != "" {
		statements = append(statements, stmt)
	}
	return statements
}

func execStatements(ctx context.Context, tx *sql.Tx, script string) error {
	for _, stmt := range splitStatements(script) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("выполнение SQL: %w", err)
		}
	}
	return nil
}

// InitDB создаёт схему и начальные данные только в пустой базе. Повторный
// вызов для уже инициализированной базы ничего не меняет.
func InitDB(dbPath string) error {
	db, err := openDB(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx := context.Background()
	var exists int
	err = db.QueryRowContext(ctx, "SELECT 1 FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' LIMIT 1").Scan(&exists)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := execStatements(ctx, tx, schemaSQL); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := execStatements(ctx, tx, seedSQL); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func loadProducts(ctx context.Context, q queryer) ([]Product, error) {
	rows, err := q.QueryContext(ctx, "SELECT id, name FROM products ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	products := make([]Product, 0)
	for rows.Next() {
		var p Product
		if err := rows.Scan(&p.ID, &p.Name); err != nil {
			return nil, err
		}
		products = append(products, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return products, nil
}

// ListProducts возвращает все товары по возрастанию id.
func ListProducts(dbPath string) ([]Product, error) {
	db, err := openDB(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return loadProducts(context.Background(), db)
}

// DateBounds возвращает минимальную и максимальную даты операций. Для пустой
// базы обе строки пустые.
func DateBounds(dbPath string) (string, string, error) {
	db, err := openDB(dbPath)
	if err != nil {
		return "", "", err
	}
	defer db.Close()
	return readDateBounds(context.Background(), db)
}

func readDateBounds(ctx context.Context, q queryer) (string, string, error) {
	var first, last sql.NullString
	err := q.QueryRowContext(ctx,
		"SELECT MIN(date), MAX(date) FROM (SELECT date FROM receipts UNION ALL SELECT date FROM sales)",
	).Scan(&first, &last)
	if err != nil {
		return "", "", err
	}
	return first.String, last.String, nil
}

func requireProduct(ctx context.Context, tx *sql.Tx, productID int64) error {
	var found int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM products WHERE id = ?", productID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return invalid("Товар %d не найден", productID)
	}
	if err != nil {
		return err
	}
	return nil
}

func validateReceiptInput(date string, productID, qty, unitCost int64) error {
	if err := validateDate(date, "date"); err != nil {
		return err
	}
	if productID < 1 {
		return invalid("product_id: допустимое значение от 1")
	}
	if qty < 1 {
		return invalid("qty: допустимое значение от 1")
	}
	if unitCost < 0 {
		return invalid("unit_cost: допустимое значение от 0")
	}
	return nil
}

func validateSaleInput(date string, productID int64, market string, qty, unitPrice, commission, logistics, advertising int64) error {
	if err := validateDate(date, "date"); err != nil {
		return err
	}
	if productID < 1 {
		return invalid("product_id: допустимое значение от 1")
	}
	if market != marketOzon && market != marketWB {
		return invalid("market: допустимы Ozon или WB")
	}
	if qty < 1 {
		return invalid("qty: допустимое значение от 1")
	}
	if unitPrice < 0 {
		return invalid("unit_price: допустимое значение от 0")
	}
	// qty и unitPrice уже неотрицательны; проверяем произведение без
	// переполнения. qty >= 1, поэтому деление на unitPrice безопасно при > 0.
	if unitPrice > 0 && qty > math.MaxInt64/unitPrice {
		return invalid("Сумма продажи (количество × цена) превышает допустимый предел.")
	}
	if commission < 0 {
		return invalid("commission: допустимое значение от 0")
	}
	if logistics < 0 {
		return invalid("logistics: допустимое значение от 0")
	}
	if advertising < 0 {
		return invalid("advertising: допустимое значение от 0")
	}
	return nil
}

// AddReceipt добавляет поступление в транзакции BEGIN IMMEDIATE. После вставки
// FIFO пересчитывается по всей истории; при дефиците в любой продаже до конца
// истории транзакция откатывается.
func AddReceipt(dbPath, date string, productID, qty, unitCost int64) (int64, error) {
	if err := validateReceiptInput(date, productID, qty, unitCost); err != nil {
		return 0, err
	}
	db, err := openDB(dbPath)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireProduct(ctx, tx, productID); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx,
		"INSERT INTO receipts (date, product_id, qty, unit_cost) VALUES (?, ?, ?, ?)",
		date, productID, qty, unitCost)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, _, err := calculateFIFO(ctx, tx, "", false); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// AddSale добавляет продажу и её расходы в одной транзакции. Проверка
// qty*unit_price выполнена до записи; после вставки FIFO проверяет всю
// историю, поэтому дефицит в любой продаже до конца периода откатывает и
// продажу, и расходы.
func AddSale(dbPath, date string, productID int64, market string, qty, unitPrice, commission, logistics, advertising int64) (int64, error) {
	if err := validateSaleInput(date, productID, market, qty, unitPrice, commission, logistics, advertising); err != nil {
		return 0, err
	}
	db, err := openDB(dbPath)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireProduct(ctx, tx, productID); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx,
		"INSERT INTO sales (date, product_id, market, qty, unit_price) VALUES (?, ?, ?, ?, ?)",
		date, productID, market, qty, unitPrice)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO sale_expenses (sale_id, commission, logistics, advertising) VALUES (?, ?, ?, ?)",
		id, commission, logistics, advertising); err != nil {
		return 0, err
	}
	if _, _, err := calculateFIFO(ctx, tx, "", false); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type fifoReceipt struct {
	id        int64
	date      string
	productID int64
	qty       int64
	unitCost  int64
}

type fifoSale struct {
	id        int64
	date      string
	productID int64
	qty       int64
}

type fifoOp struct {
	date      string
	isSale    bool
	id        int64
	productID int64
	qty       int64
	unitCost  int64
}

type fifoLot struct {
	receiptID int64
	date      string
	remaining int64
	unitCost  int64
}

func queryReceiptsFIFO(ctx context.Context, q queryer, where string, args ...any) ([]fifoReceipt, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT id, date, product_id, qty, unit_cost FROM receipts"+where+" ORDER BY date, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	receipts := make([]fifoReceipt, 0)
	for rows.Next() {
		var r fifoReceipt
		if err := rows.Scan(&r.id, &r.date, &r.productID, &r.qty, &r.unitCost); err != nil {
			return nil, err
		}
		receipts = append(receipts, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return receipts, nil
}

func querySalesFIFO(ctx context.Context, q queryer, where string, args ...any) ([]fifoSale, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT id, date, product_id, qty FROM sales"+where+" ORDER BY date, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sales := make([]fifoSale, 0)
	for rows.Next() {
		var s fifoSale
		if err := rows.Scan(&s.id, &s.date, &s.productID, &s.qty); err != nil {
			return nil, err
		}
		sales = append(sales, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return sales, nil
}

// calculateFIFO рассчитывает списания и остатки по всей истории до end
// включительно (или по всей истории, если useEnd false). FIFO общий по товару
// независимо от площадки. Порядок операций: дата, поступление раньше продажи,
// затем id.
func calculateFIFO(ctx context.Context, q queryer, end string, useEnd bool) (map[int64][]Allocation, map[int64]Stock, error) {
	where := ""
	var args []any
	if useEnd {
		where = " WHERE date <= ?"
		args = []any{end}
	}
	receipts, err := queryReceiptsFIFO(ctx, q, where, args...)
	if err != nil {
		return nil, nil, err
	}
	sales, err := querySalesFIFO(ctx, q, where, args...)
	if err != nil {
		return nil, nil, err
	}
	ops := make([]fifoOp, 0, len(receipts)+len(sales))
	for _, r := range receipts {
		ops = append(ops, fifoOp{date: r.date, isSale: false, id: r.id, productID: r.productID, qty: r.qty, unitCost: r.unitCost})
	}
	for _, s := range sales {
		ops = append(ops, fifoOp{date: s.date, isSale: true, id: s.id, productID: s.productID, qty: s.qty})
	}
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].date != ops[j].date {
			return ops[i].date < ops[j].date
		}
		if ops[i].isSale != ops[j].isSale {
			return !ops[i].isSale
		}
		return ops[i].id < ops[j].id
	})

	lotsByProduct := make(map[int64][]*fifoLot)
	allocations := make(map[int64][]Allocation)
	for _, op := range ops {
		if !op.isSale {
			lotsByProduct[op.productID] = append(lotsByProduct[op.productID], &fifoLot{
				receiptID: op.id,
				date:      op.date,
				remaining: op.qty,
				unitCost:  op.unitCost,
			})
			continue
		}
		needed := op.qty
		allocs := make([]Allocation, 0)
		for _, lot := range lotsByProduct[op.productID] {
			if needed == 0 {
				break
			}
			if lot.remaining == 0 {
				continue
			}
			take := needed
			if lot.remaining < take {
				take = lot.remaining
			}
			allocs = append(allocs, Allocation{
				ReceiptID: lot.receiptID,
				Date:      lot.date,
				Qty:       take,
				UnitCost:  lot.unitCost,
			})
			lot.remaining -= take
			needed -= take
		}
		if needed > 0 {
			return nil, nil, invalid("Недостаточно товара %d для продажи %d на %s", op.productID, op.id, op.date)
		}
		allocations[op.id] = allocs
	}

	stockByProduct := make(map[int64]Stock, len(lotsByProduct))
	for productID, lots := range lotsByProduct {
		qty := new(big.Int)
		value := new(big.Int)
		for _, lot := range lots {
			qty.Add(qty, big.NewInt(lot.remaining))
			value.Add(value, new(big.Int).Mul(big.NewInt(lot.remaining), big.NewInt(lot.unitCost)))
		}
		stockByProduct[productID] = Stock{Qty: qty, Value: value}
	}
	return allocations, stockByProduct, nil
}

func allocationCost(allocs []Allocation) *big.Int {
	total := new(big.Int)
	for _, a := range allocs {
		total.Add(total, new(big.Int).Mul(big.NewInt(a.Qty), big.NewInt(a.UnitCost)))
	}
	return total
}

func addInt(a, b *big.Int) *big.Int {
	result := new(big.Int)
	if a != nil {
		result.Add(result, a)
	}
	if b != nil {
		result.Add(result, b)
	}
	return result
}

func accumulate(b Finance, revenue, cogs, fees *big.Int) Finance {
	return Finance{
		Revenue: addInt(b.Revenue, revenue),
		Cogs:    addInt(b.Cogs, cogs),
		Fees:    addInt(b.Fees, fees),
	}
}

func finish(b Finance) Finance {
	revenue := addInt(b.Revenue, nil)
	cogs := addInt(b.Cogs, nil)
	fees := addInt(b.Fees, nil)
	costs := new(big.Int).Add(cogs, fees)
	profit := new(big.Int).Sub(revenue, costs)
	return Finance{Revenue: revenue, Cogs: cogs, Fees: fees, Costs: costs, Profit: profit}
}

type reportRow struct {
	id          int64
	date        string
	productID   int64
	market      string
	qty         int64
	unitPrice   int64
	revenue     *big.Int
	commission  int64
	logistics   int64
	advertising int64
}

func revenueFromSQL(value any) (*big.Int, error) {
	switch v := value.(type) {
	case int64:
		return big.NewInt(v), nil
	case float64:
		// SQLite переходит на REAL, когда целочисленное произведение не
		// помещается в int64. Это переполнение выручки, а не допустимое значение.
		return nil, invalid("Сумма продажи (количество × цена) превышает допустимый предел.")
	default:
		return nil, fmt.Errorf("report.sql: revenue имеет неожиданный тип %T", value)
	}
}

func loadReportRows(ctx context.Context, q queryer, start, end string) ([]reportRow, error) {
	rows, err := q.QueryContext(ctx, reportSQL, sql.Named("start", start), sql.Named("end", end))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reportRows := make([]reportRow, 0)
	for rows.Next() {
		var r reportRow
		var revenueRaw any
		if err := rows.Scan(&r.id, &r.date, &r.productID, &r.market, &r.qty, &r.unitPrice,
			&revenueRaw, &r.commission, &r.logistics, &r.advertising); err != nil {
			return nil, err
		}
		revenue, err := revenueFromSQL(revenueRaw)
		if err != nil {
			return nil, err
		}
		r.revenue = revenue
		reportRows = append(reportRows, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return reportRows, nil
}

func loadProductIDs(ctx context.Context, q queryer) ([]int64, error) {
	rows, err := q.QueryContext(ctx, "SELECT id FROM products ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func loadReceipts(ctx context.Context, q queryer, start, end string) ([]Receipt, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT id, date, product_id, qty, unit_cost FROM receipts WHERE date >= ? AND date <= ? ORDER BY date, id",
		start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	receipts := make([]Receipt, 0)
	for rows.Next() {
		var r Receipt
		if err := rows.Scan(&r.ID, &r.Date, &r.ProductID, &r.Qty, &r.UnitCost); err != nil {
			return nil, err
		}
		receipts = append(receipts, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return receipts, nil
}

// loadReportSnapshot читает отчёт и справочник товаров из одной read-транзакции.
// Все SELECT видят один снимок базы, даже если писатель коммитит параллельно.
func loadReportSnapshot(dbPath, start, end string) (*ReportData, []Product, error) {
	if err := validateReportPeriod(start, end); err != nil {
		return nil, nil, err
	}
	report, products, _, _, err := loadReportSnapshotWithPeriod(dbPath, start, end, false)
	return report, products, err
}

func validateReportPeriod(start, end string) error {
	if err := validateDate(start, "start"); err != nil {
		return err
	}
	if err := validateDate(end, "end"); err != nil {
		return err
	}
	if start > end {
		return invalid("start не может быть позже end")
	}
	return nil
}

// loadReportSnapshotWithPeriod при resolveBounds читает границы периода внутри
// той же read-only транзакции, до чтения финансов и строк отчёта.
func loadReportSnapshotWithPeriod(dbPath, start, end string, resolveBounds bool) (*ReportData, []Product, string, string, error) {
	db, err := openDB(dbPath)
	if err != nil {
		return nil, nil, "", "", err
	}
	defer db.Close()
	ctx := context.Background()
	// ReadOnly оставляет BEGIN отложенным, несмотря на _txlock=immediate в DSN,
	// и удерживает один SHARED-снимок на все SELECT до конца функции.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, "", "", err
	}
	defer tx.Rollback()
	if resolveBounds {
		start, end, err = readDateBounds(ctx, tx)
		if err != nil {
			return nil, nil, "", "", err
		}
		if start == "" || end == "" {
			return nil, nil, "", "", invalid("В базе ещё нет операций. Укажите период вручную.")
		}
		if err := validateReportPeriod(start, end); err != nil {
			return nil, nil, "", "", err
		}
	}

	reportRows, err := loadReportRows(ctx, tx, start, end)
	if err != nil {
		return nil, nil, "", "", err
	}
	allocations, stockByProduct, err := calculateFIFO(ctx, tx, end, true)
	if err != nil {
		return nil, nil, "", "", err
	}
	productIDs, err := loadProductIDs(ctx, tx)
	if err != nil {
		return nil, nil, "", "", err
	}
	receipts, err := loadReceipts(ctx, tx, start, end)
	if err != nil {
		return nil, nil, "", "", err
	}
	products, err := loadProducts(ctx, tx)
	if err != nil {
		return nil, nil, "", "", err
	}

	total := Finance{}
	byProduct := make(map[int64]Finance)
	byMarket := make(map[string]Finance)
	sales := make([]Sale, 0, len(reportRows))
	for _, row := range reportRows {
		allocs, ok := allocations[row.id]
		if !ok {
			return nil, nil, "", "", fmt.Errorf("report: не найдены FIFO-списания продажи %d", row.id)
		}
		cogs := allocationCost(allocs)
		fees := addInt(big.NewInt(row.commission), big.NewInt(row.logistics))
		fees = addInt(fees, big.NewInt(row.advertising))
		total = accumulate(total, row.revenue, cogs, fees)
		byProduct[row.productID] = accumulate(byProduct[row.productID], row.revenue, cogs, fees)
		byMarket[row.market] = accumulate(byMarket[row.market], row.revenue, cogs, fees)
		sales = append(sales, Sale{
			ID:          row.id,
			Date:        row.date,
			ProductID:   row.productID,
			Market:      row.market,
			Qty:         row.qty,
			UnitPrice:   row.unitPrice,
			Revenue:     row.revenue,
			Cogs:        cogs,
			Commission:  row.commission,
			Logistics:   row.logistics,
			Advertising: row.advertising,
			Allocations: allocs,
		})
	}
	total = finish(total)
	for id, bucket := range byProduct {
		byProduct[id] = finish(bucket)
	}
	for market, bucket := range byMarket {
		byMarket[market] = finish(bucket)
	}

	stock := make(map[int64]Stock, len(productIDs))
	for _, id := range productIDs {
		stock[id] = Stock{Qty: new(big.Int), Value: new(big.Int)}
	}
	for id, position := range stockByProduct {
		stock[id] = position
	}

	return &ReportData{
		Total:     total,
		ByProduct: byProduct,
		ByMarket:  byMarket,
		Stock:     stock,
		Receipts:  receipts,
		Sales:     sales,
	}, products, start, end, nil
}

// Report строит отчёт за [start, end]. Строки продаж берутся из report.sql;
// FIFO считается по всей истории до end, поэтому начало периода не обрезает
// историю, а конец включителен.
func Report(dbPath, start, end string) (*ReportData, error) {
	report, _, err := loadReportSnapshot(dbPath, start, end)
	return report, err
}
