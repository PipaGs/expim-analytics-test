package main

import (
	"bytes"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

type httpResponse struct {
	status int
	header http.Header
	body   string
}

type httpHarness struct {
	t      *testing.T
	dbPath string
	server *httptest.Server
	client *http.Client
}

func newHTTPHarness(t *testing.T) *httpHarness {
	t.Helper()
	dbPath := newTestDB(t)
	server := httptest.NewServer(newHandler(dbPath))
	t.Cleanup(server.Close)
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &httpHarness{t: t, dbPath: dbPath, server: server, client: client}
}

func (h *httpHarness) do(req *http.Request) httpResponse {
	h.t.Helper()
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", req.Method, req.URL.RequestURI(), err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("чтение тела ответа: %v", err)
	}
	return httpResponse{status: resp.StatusCode, header: resp.Header, body: string(body)}
}

func (h *httpHarness) get(rawPath string) httpResponse {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodGet, h.server.URL+rawPath, nil)
	if err != nil {
		h.t.Fatalf("NewRequest: %v", err)
	}
	return h.do(req)
}

func (h *httpHarness) post(path string, fields url.Values) httpResponse {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.server.URL+path, strings.NewReader(fields.Encode()))
	if err != nil {
		h.t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return h.do(req)
}

func validReceiptFields() url.Values {
	return url.Values{
		"start":      {"2026-12-01"},
		"end":        {"2026-12-07"},
		"date":       {"2026-12-08"},
		"product_id": {"1"},
		"qty":        {"1"},
		"unit_cost":  {"100"},
	}
}

func validSaleFields() url.Values {
	return url.Values{
		"start":       {"2026-12-01"},
		"end":         {"2026-12-07"},
		"date":        {"2026-12-08"},
		"product_id":  {"1"},
		"market":      {"Ozon"},
		"qty":         {"1"},
		"unit_price":  {"100"},
		"commission":  {"0"},
		"logistics":   {"0"},
		"advertising": {"0"},
	}
}

func requireHTMLResponse(t *testing.T, res httpResponse, wantStatus int) {
	t.Helper()
	if res.status != wantStatus {
		t.Fatalf("status = %d, want %d; body:\n%s", res.status, wantStatus, res.body)
	}
	if got := res.header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/html; charset=utf-8", got)
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := res.header.Get("Content-Length"); got != strconv.Itoa(len(res.body)) {
		t.Errorf("Content-Length = %q, want %d", got, len(res.body))
	}
}

func requireContains(t *testing.T, label, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s: нет подстроки %q", label, want)
		}
	}
}

func requireNotContains(t *testing.T, label, body string, unwanted ...string) {
	t.Helper()
	for _, bad := range unwanted {
		if strings.Contains(body, bad) {
			t.Errorf("%s: найдена неожиданная подстрока %q", label, bad)
		}
	}
}

func requireRedirect(t *testing.T, res httpResponse, location string) {
	t.Helper()
	if res.status != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303; body:\n%s", res.status, res.body)
	}
	if got := res.header.Get("Location"); got != location {
		t.Errorf("Location = %q, want %q", got, location)
	}
	if got := res.header.Get("Content-Length"); got != "0" {
		t.Errorf("Content-Length = %q, want 0", got)
	}
	if res.body != "" {
		t.Errorf("тело 303 должно быть пустым, получено %q", res.body)
	}
}

func TestHTTPSuccessfulForms(t *testing.T) {
	s := newHTTPHarness(t)

	receiptFields := validReceiptFields()
	receiptFields.Set("date", "2026-12-02")
	receiptFields.Set("unit_cost", " 900,50 ")
	res := s.post("/receipts", receiptFields)
	requireRedirect(t, res, "/?start=2026-12-01&end=2026-12-07")

	r := mustReport(t, s.dbPath, "2026-12-01", "2026-12-07")
	wantReceipt := Receipt{ID: 4, Date: "2026-12-02", ProductID: 1, Qty: 1, UnitCost: 90050}
	foundReceipt := false
	for _, receipt := range r.Receipts {
		if receipt.ID == 4 {
			foundReceipt = true
			if receipt != wantReceipt {
				t.Errorf("receipt 4 = %+v, want %+v", receipt, wantReceipt)
			}
		}
	}
	if len(r.Receipts) != 4 || !foundReceipt {
		t.Fatalf("Receipts = %+v, ожидалась добавленная позиция %+v", r.Receipts, wantReceipt)
	}

	saleFields := validSaleFields()
	saleFields.Set("date", "2026-12-05")
	saleFields.Set("product_id", "2")
	saleFields.Set("market", "WB")
	saleFields.Set("qty", "2")
	saleFields.Set("unit_price", "1200,5")
	saleFields.Set("commission", "0")
	saleFields.Set("logistics", "10")
	saleFields.Set("advertising", "0,5")
	res = s.post("/sales", saleFields)
	requireRedirect(t, res, "/?start=2026-12-01&end=2026-12-07")

	r = mustReport(t, s.dbPath, "2026-12-01", "2026-12-07")
	newSale := saleByID(t, r, 4)
	if newSale.Date != "2026-12-05" || newSale.ProductID != 2 || newSale.Market != "WB" || newSale.Qty != 2 || newSale.UnitPrice != 120050 {
		t.Errorf("sale4 fields = %+v", newSale)
	}
	if newSale.Revenue.Cmp(big.NewInt(240100)) != 0 || newSale.Cogs.Cmp(big.NewInt(120000)) != 0 {
		t.Errorf("sale4 revenue/cogs = %s/%s, want 240100/120000", bigString(newSale.Revenue), bigString(newSale.Cogs))
	}
	if newSale.Commission != 0 || newSale.Logistics != 1000 || newSale.Advertising != 50 {
		t.Errorf("sale4 expenses = %d/%d/%d, want 0/1000/50", newSale.Commission, newSale.Logistics, newSale.Advertising)
	}

	// После успешных форм отчёт открывается по сохранённому периоду и показывает новые данные.
	res = s.get("/?start=2026-12-01&end=2026-12-07")
	requireHTMLResponse(t, res, http.StatusOK)
	requireContains(t, "отчёт после форм", res.body,
		`value="2026-12-01"`,
		`value="2026-12-07"`,
		`data-sale-id="4"`,
		"1 200,50 ₽",
		"2 401,00 ₽",
		"900,50 ₽",
	)

	// GET / без параметров берёт границы из базы.
	res = s.get("/")
	requireHTMLResponse(t, res, http.StatusOK)
	requireContains(t, "отчёт за весь период", res.body,
		`value="2026-12-01"`,
		`value="2026-12-07"`,
		`<input type="hidden" name="start" value="2026-12-01">`,
		`<input type="hidden" name="end" value="2026-12-07">`,
	)
}

func TestHTTPValidationFailureKeepsDB(t *testing.T) {
	s := newHTTPHarness(t)
	before := snapshotDB(t, s.dbPath)

	type testCase struct {
		name      string
		path      string
		fields    url.Values
		wantError string
	}
	var cases []testCase
	addReceiptCase := func(name string, mutate func(url.Values), wantError string) {
		f := validReceiptFields()
		mutate(f)
		cases = append(cases, testCase{name, "/receipts", f, wantError})
	}
	addSaleCase := func(name string, mutate func(url.Values), wantError string) {
		f := validSaleFields()
		mutate(f)
		cases = append(cases, testCase{name, "/sales", f, wantError})
	}

	addReceiptCase("receipt qty zero", func(f url.Values) { f.Set("qty", "0") }, "Ошибка: Поле «Количество»: укажите целое число больше нуля.")
	addReceiptCase("receipt qty fractional", func(f url.Values) { f.Set("qty", "1.5") }, "Ошибка: Поле «Количество»: укажите целое число больше нуля.")
	addReceiptCase("receipt qty too big", func(f url.Values) { f.Set("qty", "9223372036854775808") }, "Ошибка: Поле «Количество»: слишком большое число.")
	addReceiptCase("receipt date bad calendar", func(f url.Values) { f.Set("date", "2026-02-30") }, "Ошибка: Такой календарной даты не существует.")
	addReceiptCase("receipt date bad format", func(f url.Values) { f.Set("date", "08.12.2026") }, "Ошибка: Дата должна быть указана в формате ГГГГ-ММ-ДД.")
	addReceiptCase("receipt product unknown", func(f url.Values) { f.Set("product_id", "99") }, "Ошибка: Выберите существующий товар.")
	addReceiptCase("receipt product not number", func(f url.Values) { f.Set("product_id", "abc") }, "Ошибка: Выберите существующий товар.")
	addReceiptCase("receipt cost three decimals", func(f url.Values) { f.Set("unit_cost", "12.345") }, "Ошибка: Поле «Цена закупки»: укажите неотрицательную сумму в рублях с точностью до двух знаков.")
	addReceiptCase("receipt cost negative", func(f url.Values) { f.Set("unit_cost", "-1") }, "Ошибка: Поле «Цена закупки»: укажите неотрицательную сумму в рублях с точностью до двух знаков.")
	addReceiptCase("receipt cost empty", func(f url.Values) { f.Set("unit_cost", "") }, "Ошибка: Поле «Цена закупки»: заполните сумму; 0 — допустимое значение.")
	addReceiptCase("receipt cost too big", func(f url.Values) { f.Set("unit_cost", "92233720368547758.08") }, "Ошибка: Поле «Цена закупки»: сумма слишком велика.")
	addReceiptCase("receipt cost huge", func(f url.Values) { f.Set("unit_cost", "999999999999999999999999") }, "Ошибка: Поле «Цена закупки»: сумма слишком велика.")

	addSaleCase("sale market invalid", func(f url.Values) { f.Set("market", "Yandex") }, "Ошибка: Укажите площадку Ozon или WB.")
	addSaleCase("sale commission missing", func(f url.Values) { f.Del("commission") }, "Ошибка: Поле «Комиссия»: заполните сумму; 0 — допустимое значение.")
	addSaleCase("sale advertising negative", func(f url.Values) { f.Set("advertising", "-1") }, "Ошибка: Поле «Реклама»: укажите неотрицательную сумму в рублях с точностью до двух знаков.")
	addSaleCase("sale logistics exponent", func(f url.Values) { f.Set("logistics", "1e3") }, "Ошибка: Поле «Логистика»: укажите неотрицательную сумму в рублях с точностью до двух знаков.")
	addSaleCase("sale product unknown", func(f url.Values) { f.Set("product_id", "0") }, "Ошибка: Выберите существующий товар.")
	addSaleCase("sale qty overflow", func(f url.Values) {
		f.Set("qty", "2")
		f.Set("unit_price", "46116860184273879.04")
	}, "Ошибка: Сумма продажи (количество × цена) превышает допустимый предел.")
	addSaleCase("sale shortage", func(f url.Values) {
		f.Set("qty", "100")
	}, "Ошибка: Недостаточно товара 1 для продажи 4 на 2026-12-08")

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := s.post(tc.path, tc.fields)
			requireHTMLResponse(t, res, http.StatusBadRequest)
			requireContains(t, "страница ошибки полей", res.body,
				`<section id="error">`,
				`<p class="error" role="alert">`,
				tc.wantError,
				"<h2>Сводка</h2>",
				"Остатки на конец периода",
				"Добавить поступление",
				"Добавить продажу",
				"Таблица широкая — прокрутите её по горизонтали.",
				`value="2026-12-01"`,
				`value="2026-12-07"`,
			)
			requireNotContains(t, "страница ошибки полей", res.body,
				"Открыть отчёт за весь период",
			)
			if after := snapshotDB(t, s.dbPath); after != before {
				t.Errorf("БД изменилась после ошибки валидации\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestHTTPPeriodErrors(t *testing.T) {
	s := newHTTPHarness(t)
	before := snapshotDB(t, s.dbPath)

	getCases := []struct {
		name      string
		path      string
		wantError string
	}{
		{"start after end", "/?start=2026-12-07&end=2026-12-01", "Ошибка: Начало периода не может быть позже конца."},
		{"bad start format", "/?start=07.12.2026&end=2026-12-07", "Ошибка: Дата должна быть указана в формате ГГГГ-ММ-ДД."},
		{"bad end calendar", "/?start=2026-12-01&end=2026-13-01", "Ошибка: Такой календарной даты не существует."},
		{"only start", "/?start=2026-12-01", "Ошибка: Укажите обе границы периода."},
		{"only end", "/?end=2026-12-07", "Ошибка: Укажите обе границы периода."},
	}
	for _, tc := range getCases {
		t.Run("GET "+tc.name, func(t *testing.T) {
			res := s.get(tc.path)
			requireHTMLResponse(t, res, http.StatusBadRequest)
			requireContains(t, "простая страница ошибки", res.body,
				`<section id="error">`,
				`<p class="error" role="alert">`,
				tc.wantError,
				"Открыть отчёт за весь период",
			)
			requireNotContains(t, "простая страница ошибки", res.body,
				"<h2>Сводка</h2>",
				"Остатки на конец периода",
				"Добавить продажу",
			)
		})
	}

	// Ошибка периода в POST даёт простую страницу ошибки, а не отчёт.
	fields := validReceiptFields()
	fields.Set("start", "2026-12-07")
	fields.Set("end", "2026-12-01")
	res := s.post("/receipts", fields)
	requireHTMLResponse(t, res, http.StatusBadRequest)
	requireContains(t, "POST ошибка периода", res.body,
		"Ошибка: Начало периода не может быть позже конца.",
		"Открыть отчёт за весь период",
	)
	requireNotContains(t, "POST ошибка периода", res.body, "<h2>Сводка</h2>")

	fields = validSaleFields()
	fields.Set("start", "2026-02-30")
	res = s.post("/sales", fields)
	requireHTMLResponse(t, res, http.StatusBadRequest)
	requireContains(t, "POST ошибка даты периода", res.body,
		"Ошибка: Такой календарной даты не существует.",
		"Открыть отчёт за весь период",
	)
	requireNotContains(t, "POST ошибка даты периода", res.body, "<h2>Сводка</h2>")

	if after := snapshotDB(t, s.dbPath); after != before {
		t.Errorf("БД изменилась после ошибок периода")
	}

	// Пустая база: период по умолчанию не из чего построить.
	clearAllTables(t, s.dbPath)
	res = s.get("/")
	requireHTMLResponse(t, res, http.StatusBadRequest)
	requireContains(t, "пустая база", res.body,
		"Ошибка: В базе ещё нет операций. Укажите период вручную.",
		"Открыть отчёт за весь период",
	)
	requireNotContains(t, "пустая база", res.body, "<h2>Сводка</h2>")
}

func TestHTTPDefaultPeriodRejectsInvalidStoredDates(t *testing.T) {
	cases := []struct {
		name      string
		date      string
		wantError string
	}{
		{"invalid start in DB", "2026-02-30", "Ошибка: start: неверная календарная дата"},
		{"invalid end in DB", "2027-02-30", "Ошибка: end: неверная календарная дата"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newHTTPHarness(t)
			db, err := openDB(s.dbPath)
			if err != nil {
				t.Fatalf("openDB: %v", err)
			}
			if _, err := db.Exec("INSERT INTO receipts (date, product_id, qty, unit_cost) VALUES (?, 1, 1, 10000)", tc.date); err != nil {
				db.Close()
				t.Fatalf("INSERT invalid receipt: %v", err)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("close DB: %v", err)
			}
			before := snapshotDB(t, s.dbPath)
			res := s.get("/")
			requireHTMLResponse(t, res, http.StatusBadRequest)
			requireContains(t, "невалидная дата из БД", res.body,
				`<section id="error">`,
				`<p class="error" role="alert">`,
				tc.wantError,
				"Открыть отчёт за весь период",
			)
			requireNotContains(t, "невалидная дата из БД", res.body,
				"<h2>Сводка</h2>",
				"Остатки на конец периода",
				"Добавить продажу",
			)
			if after := snapshotDB(t, s.dbPath); after != before {
				t.Errorf("БД изменилась после ошибки валидации даты из БД")
			}
		})
	}
}

func TestHTTPFilterAndSaleDetails(t *testing.T) {
	s := newHTTPHarness(t)

	// Фильтр 06–07.12: ранние продажи не попадают в выручку, но их FIFO-расход
	// уже учтён в остатках; границы периода отображаются в форме.
	res := s.get("/?start=2026-12-06&end=2026-12-07")
	requireHTMLResponse(t, res, http.StatusOK)
	requireContains(t, "фильтр 06–07", res.body,
		`value="2026-12-06"`,
		`value="2026-12-07"`,
		`<option value="Ozon">Ozon</option>`,
		`<option value="WB">WB</option>`,
		"3 900,00 ₽",
		"24,62%",
		`data-sale-id="2"`,
		`data-sale-id="3"`,
		"Поступлений за период нет.",
		"1 800,00 ₽",
		`<a class="detail-link" href="/?start=2026-12-06&amp;end=2026-12-07&amp;sale_id=2">Детали</a>`,
	)
	requireNotContains(t, "фильтр 06–07", res.body,
		`data-sale-id="1"`,
		"6 900,00 ₽",
		"23,33%",
	)
	// Заголовок раздела «Поступления» есть всегда; проверяем отсутствие строки.
	requireContains(t, "фильтр 06–07", res.body, "<h2>Поступления</h2>")

	// Детализация sale_id=1 за полный период.
	res = s.get("/?start=2026-12-01&end=2026-12-07&sale_id=1")
	requireHTMLResponse(t, res, http.StatusOK)
	requireContains(t, "детализация sale 1", res.body,
		`<section id="sale-detail">`,
		"<h2>Детализация продажи № 1</h2>",
		"Параметры продажи",
		"Списания FIFO",
		"Себестоимость FIFO",
		"<td>№ 1</td>",
		"<td>№ 2</td>",
		"800,00 ₽",
		"1 000,00 ₽",
		"1 800,00 ₽",
		">Скрыть</a>",
		`href="/?start=2026-12-01&amp;end=2026-12-07&amp;sale_id=2">Детали</a>`,
	)
	// У выбранной продажи ссылка «Скрыть» без sale_id, у остальных — с sale_id.
	requireContains(t, "детализация sale 1", res.body,
		`href="/?start=2026-12-01&amp;end=2026-12-07">Скрыть</a>`,
	)

	// Детализация sale_id=2.
	res = s.get("/?start=2026-12-01&end=2026-12-07&sale_id=2")
	requireHTMLResponse(t, res, http.StatusOK)
	requireContains(t, "детализация sale 2", res.body,
		"<h2>Детализация продажи № 2</h2>",
		"<td>№ 2</td>",
		">Скрыть</a>",
	)
	requireNotContains(t, "детализация sale 2", res.body, "Детализация продажи № 1")

	// Продажа вне периода, неизвестный и нечисловой sale_id — просто без детализации.
	for _, suffix := range []string{"sale_id=1", "sale_id=999", "sale_id=abc"} {
		res = s.get("/?start=2026-12-06&end=2026-12-07&" + suffix)
		requireHTMLResponse(t, res, http.StatusOK)
		if strings.Contains(res.body, `id="sale-detail"`) {
			t.Errorf("%s: детализация не должна показываться", suffix)
		}
		requireContains(t, suffix, res.body, "3 900,00 ₽", "24,62%")
	}

	// Период без продаж после всех операций: маржа «—», пустые таблицы,
	// остатки на конец периода равны итоговым остаткам всей истории.
	res = s.get("/?start=2027-01-01&end=2027-01-02")
	requireHTMLResponse(t, res, http.StatusOK)
	requireContains(t, "пустой период", res.body,
		"—",
		"1 000,00 ₽",
		"1 800,00 ₽",
		"2 800,00 ₽",
		"4 шт.",
		`<tr class="total"><td>Итого</td><td class="num">4 шт.</td><td class="num">2 800,00 ₽</td></tr>`,
	)
	if got := strings.Count(res.body, "Продаж за период нет."); got != 3 {
		t.Errorf("в пустом периоде сообщение «Продаж за период нет.» встречается %d раз, want 3", got)
	}
	if got := strings.Count(res.body, "Поступлений за период нет."); got != 1 {
		t.Errorf("в пустом периоде сообщение «Поступлений за период нет.» встречается %d раз, want 1", got)
	}

	// Период до всех операций: остатки на его конец нулевые, потому что
	// поступлений и продаж до конца периода ещё не было.
	res = s.get("/?start=2021-01-01&end=2021-01-02")
	requireHTMLResponse(t, res, http.StatusOK)
	requireContains(t, "период до операций", res.body,
		"—",
		"0 шт.",
		"0,00 ₽",
		`<tr class="total"><td>Итого</td><td class="num">0 шт.</td><td class="num">0,00 ₽</td></tr>`,
	)
	requireNotContains(t, "период до операций", res.body, "1 800,00 ₽", "2 800,00 ₽")

	// Ранний период 01–04.12: продаж ещё нет, остатки до первых продаж.
	res = s.get("/?start=2026-12-01&end=2026-12-04")
	requireHTMLResponse(t, res, http.StatusOK)
	requireContains(t, "ранний период", res.body,
		"—",
		"3 800,00 ₽", // товар А: 1×800 + 3×1000 рублей
		"3 000,00 ₽", // товар Б: 5×600 рублей
		"6 800,00 ₽", // итого запасы
	)
	requireNotContains(t, "ранний период", res.body, "data-sale-id=")
}

func TestHTTPNotFound(t *testing.T) {
	s := newHTTPHarness(t)
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/nope"},
		{http.MethodGet, "/receipts"},
		{http.MethodGet, "/sales"},
		{http.MethodGet, "/index.html"},
		{http.MethodPost, "/nope"},
		{http.MethodPost, "/"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			var res httpResponse
			if tc.method == http.MethodGet {
				res = s.get(tc.path)
			} else {
				res = s.post(tc.path, url.Values{})
			}
			requireHTMLResponse(t, res, http.StatusNotFound)
			requireContains(t, "404", res.body,
				"Ошибка: Страница не найдена.",
				"Открыть отчёт за весь период",
			)
			requireNotContains(t, "404", res.body, "<h2>Сводка</h2>")
		})
	}
}

func TestHTTPLeadingSlashes(t *testing.T) {
	s := newHTTPHarness(t)
	res := s.get("//")
	requireHTMLResponse(t, res, http.StatusOK)
	requireContains(t, "GET //", res.body,
		`<h2>Сводка</h2>`,
		"1 610,00 ₽",
		`name="start" value="2026-12-01"`,
		`name="end" value="2026-12-07"`,
		`href="/?start=2026-12-01&amp;end=2026-12-07&amp;sale_id=1"`,
	)
}

func TestHTTPFormDecodingErrors(t *testing.T) {
	s := newHTTPHarness(t)
	before := snapshotDB(t, s.dbPath)

	// Нет заголовка Content-Length: запрос уходит в handler напрямую, как это
	// бывает у HTTP/1.0-клиента без длины тела.
	req := httptest.NewRequest(http.MethodPost, "/receipts", nil)
	rec := httptest.NewRecorder()
	newHandler(s.dbPath).ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("без Content-Length: status = %d, want 400", rec.Code)
	}
	requireContains(t, "без Content-Length", rec.Body.String(),
		"Ошибка: Не указан размер формы.",
		"Открыть отчёт за весь период",
	)
	requireNotContains(t, "без Content-Length", rec.Body.String(), "<h2>Сводка</h2>")

	// Нечисловой Content-Length.
	req = httptest.NewRequest(http.MethodPost, "/receipts", strings.NewReader("date=2026-12-08"))
	req.Header.Set("Content-Length", "abc")
	rec = httptest.NewRecorder()
	newHandler(s.dbPath).ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("нечисловой Content-Length: status = %d, want 400", rec.Code)
	}
	requireContains(t, "нечисловой Content-Length", rec.Body.String(),
		"Ошибка: Неверный размер формы.",
	)

	// Отрицательный Content-Length.
	req = httptest.NewRequest(http.MethodPost, "/receipts", strings.NewReader("date=2026-12-08"))
	req.Header.Set("Content-Length", "-5")
	rec = httptest.NewRecorder()
	newHandler(s.dbPath).ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("отрицательный Content-Length: status = %d, want 400", rec.Code)
	}
	requireContains(t, "отрицательный Content-Length", rec.Body.String(),
		"Ошибка: Неверный размер формы.",
	)

	// Не UTF-8 тело запроса отклоняется до разбора полей.
	req, err := http.NewRequest(http.MethodPost, s.server.URL+"/receipts", bytes.NewReader([]byte{0xff, 0xfe, 'a', '=', 'b'}))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res := s.do(req)
	requireHTMLResponse(t, res, http.StatusBadRequest)
	requireContains(t, "не UTF-8", res.body,
		"Ошибка: Форма должна быть в кодировке UTF-8.",
		"Открыть отчёт за весь период",
	)
	requireNotContains(t, "не UTF-8", res.body, "<h2>Сводка</h2>")

	if after := snapshotDB(t, s.dbPath); after != before {
		t.Errorf("БД изменилась после ошибок разбора формы")
	}
}

func TestMoneyAndMarginFormatting(t *testing.T) {
	moneyCases := []struct {
		kopecks int64
		want    string
	}{
		{161000, "1 610,00 ₽"},
		{0, "0,00 ₽"},
		{5, "0,05 ₽"},
		{-5, "-0,05 ₽"},
		{123456789, "1 234 567,89 ₽"},
		{-123456789, "-1 234 567,89 ₽"},
		{100, "1,00 ₽"},
		{99999, "999,99 ₽"},
	}
	for _, tc := range moneyCases {
		if got := moneyText(big.NewInt(tc.kopecks)); got != tc.want {
			t.Errorf("moneyText(%d) = %q, want %q", tc.kopecks, got, tc.want)
		}
	}
	huge, ok := new(big.Int).SetString("1844674407370955161400", 10)
	if !ok {
		t.Fatal("не разобрано большое число")
	}
	if got, want := moneyText(huge), "18 446 744 073 709 551 614,00 ₽"; got != want {
		t.Errorf("moneyText(huge) = %q, want %q", got, want)
	}

	finance := func(revenue, profit int64) Finance {
		return Finance{Revenue: big.NewInt(revenue), Profit: big.NewInt(profit)}
	}
	marginCases := []struct {
		name string
		item Finance
		want string
	}{
		{"full period total", finance(690000, 161000), "23,33%"},
		{"late period", finance(390000, 96000), "24,62%"},
		{"exact third", finance(3, 1), "33,33%"},
		{"zero revenue", finance(0, 0), "—"},
		{"zero revenue with loss", finance(0, -100), "—"},
		{"negative profit", finance(300, -100), "-33,33%"},
		{"zero profit", finance(300, 0), "0,00%"},
		{"rounded up", finance(200, 1), "0,50%"},
		{"exact half 2.675 rounds to even up", finance(4000, 107), "2,68%"},
		{"exact half -2.675 rounds to even up", finance(4000, -107), "-2,68%"},
		{"exact half 2.685 rounds to even down", finance(20000, 537), "2,68%"},
		{"exact half -2.685 rounds to even down", finance(20000, -537), "-2,68%"},
	}
	for _, tc := range marginCases {
		if got := marginText(tc.item); got != tc.want {
			t.Errorf("%s: marginText = %q, want %q", tc.name, got, tc.want)
		}
	}

	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(30), nil)
	hugeTie := Finance{
		Revenue: new(big.Int).Mul(big.NewInt(4000), scale),
		Profit:  new(big.Int).Mul(big.NewInt(107), scale),
	}
	if got := marginText(hugeTie); got != "2,68%" {
		t.Errorf("большие числа на ровной половине: marginText = %q, want 2,68%%", got)
	}
	hugeProfit := new(big.Int).Exp(big.NewInt(10), big.NewInt(398), nil)
	wantHuge := new(big.Int).Exp(big.NewInt(10), big.NewInt(400), nil).String() + ",00%"
	if got := marginText(Finance{Revenue: big.NewInt(1), Profit: hugeProfit}); got != wantHuge {
		t.Errorf("большая маржа: marginText = %q, want %q", got, wantHuge)
	}
}

func clearAllTables(t *testing.T, dbPath string) {
	t.Helper()
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()
	for _, table := range []string{"sale_expenses", "sales", "receipts", "products"} {
		if _, err := db.Exec("DELETE FROM " + table); err != nil {
			t.Fatalf("DELETE FROM %s: %v", table, err)
		}
	}
}
