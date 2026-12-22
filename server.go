package main

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	_ "embed"
)

//go:embed index.html
var indexHTML string

var (
	pageTemplate = template.Must(template.New("index.html").Parse(indexHTML))
	moneyRE      = regexp.MustCompile("^[0-9]+(?:[.,][0-9]{1,2})?$")
	intRE        = regexp.MustCompile("^[0-9]+$")
)

type server struct {
	dbPath string
}

// newHandler собирает HTTP-обработчик отчёта поверх файла SQLite.
func newHandler(dbPath string) http.Handler {
	return &server{dbPath: dbPath}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleGet(w, r)
	case http.MethodPost:
		s.handlePost(w, r)
	default:
		s.writeSimpleError(w, http.StatusNotFound, "Страница не найдена.")
	}
}

func (s *server) handleGet(w http.ResponseWriter, r *http.Request) {
	if strings.Trim(r.URL.Path, "/") != "" {
		s.writeSimpleError(w, http.StatusNotFound, "Страница не найдена.")
		return
	}
	q := r.URL.Query()
	var start, end string
	if strings.TrimSpace(q.Get("start")) != "" || strings.TrimSpace(q.Get("end")) != "" {
		var err error
		start, end, err = s.resolvePeriod(q.Get("start"), q.Get("end"))
		if err != nil {
			s.writeError(w, err)
			return
		}
	}
	page, err := s.buildReportPage(start, end, "", parseSaleID(q.Get("sale_id")))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeHTML(w, http.StatusOK, page)
}

func (s *server) handlePost(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path != "/receipts" && path != "/sales" {
		s.writeSimpleError(w, http.StatusNotFound, "Страница не найдена.")
		return
	}
	fields, err := readForm(r)
	if err != nil {
		s.writeError(w, err)
		return
	}
	start, end, err := s.resolvePeriod(fields.Get("start"), fields.Get("end"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if path == "/receipts" {
		err = s.addReceipt(fields)
	} else {
		err = s.addSale(fields)
	}
	if err != nil {
		var vErr *ValidationError
		if !errors.As(err, &vErr) {
			s.writeError(w, err)
			return
		}
		// Ошибка полей показывается на полной странице отчёта за тот период,
		// который был передан формой; данные не меняются.
		page, pageErr := s.buildReportPage(start, end, vErr.Message, nil)
		if pageErr != nil {
			s.writeError(w, pageErr)
			return
		}
		s.writeHTML(w, http.StatusBadRequest, page)
		return
	}
	w.Header().Set("Location", reportURL(start, end, nil))
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusSeeOther)
}

func (s *server) addReceipt(fields url.Values) error {
	products, err := ListProducts(s.dbPath)
	if err != nil {
		return err
	}
	dateValue, err := parseDate(fields.Get("date"))
	if err != nil {
		return err
	}
	productID, err := parseProduct(fields.Get("product_id"), products)
	if err != nil {
		return err
	}
	qty, err := parsePositiveInt(fields.Get("qty"), "Количество")
	if err != nil {
		return err
	}
	unitCost, err := parseMoney(fields.Get("unit_cost"), "Цена закупки")
	if err != nil {
		return err
	}
	_, err = AddReceipt(s.dbPath, dateValue, productID, qty, unitCost)
	return err
}

func (s *server) addSale(fields url.Values) error {
	products, err := ListProducts(s.dbPath)
	if err != nil {
		return err
	}
	dateValue, err := parseDate(fields.Get("date"))
	if err != nil {
		return err
	}
	productID, err := parseProduct(fields.Get("product_id"), products)
	if err != nil {
		return err
	}
	market, err := parseMarket(fields.Get("market"))
	if err != nil {
		return err
	}
	qty, err := parsePositiveInt(fields.Get("qty"), "Количество")
	if err != nil {
		return err
	}
	unitPrice, err := parseMoney(fields.Get("unit_price"), "Цена продажи")
	if err != nil {
		return err
	}
	commission, err := parseMoney(fields.Get("commission"), "Комиссия")
	if err != nil {
		return err
	}
	logistics, err := parseMoney(fields.Get("logistics"), "Логистика")
	if err != nil {
		return err
	}
	advertising, err := parseMoney(fields.Get("advertising"), "Реклама")
	if err != nil {
		return err
	}
	_, err = AddSale(s.dbPath, dateValue, productID, market, qty, unitPrice, commission, logistics, advertising)
	return err
}

func (s *server) resolvePeriod(startValue, endValue string) (string, string, error) {
	startText := strings.TrimSpace(startValue)
	endText := strings.TrimSpace(endValue)
	if startText == "" && endText == "" {
		start, end, err := DateBounds(s.dbPath)
		if err != nil {
			return "", "", err
		}
		if start == "" || end == "" {
			return "", "", invalid("В базе ещё нет операций. Укажите период вручную.")
		}
		return start, end, nil
	}
	if startText == "" || endText == "" {
		return "", "", invalid("Укажите обе границы периода.")
	}
	start, err := parseDate(startText)
	if err != nil {
		return "", "", err
	}
	end, err := parseDate(endText)
	if err != nil {
		return "", "", err
	}
	if start > end {
		return "", "", invalid("Начало периода не может быть позже конца.")
	}
	return start, end, nil
}

func parseDate(value string) (string, error) {
	text := strings.TrimSpace(value)
	if !isoDateRe.MatchString(text) {
		return "", invalid("Дата должна быть указана в формате ГГГГ-ММ-ДД.")
	}
	if !validCalendarDate(text) {
		return "", invalid("Такой календарной даты не существует.")
	}
	return text, nil
}

// parseMoney переводит рубли из формы в копейки целочисленно, через big.Int,
// чтобы не терять точность и не переполнять int64.
func parseMoney(value, label string) (int64, error) {
	text := strings.TrimSpace(value)
	if text == "" {
		return 0, invalid("Поле «%s»: заполните сумму; 0 — допустимое значение.", label)
	}
	if !moneyRE.MatchString(text) {
		return 0, invalid("Поле «%s»: укажите неотрицательную сумму в рублях с точностью до двух знаков.", label)
	}
	whole, fraction, _ := strings.Cut(strings.ReplaceAll(text, ",", "."), ".")
	for len(fraction) < 2 {
		fraction += "0"
	}
	amount, ok := new(big.Int).SetString(whole, 10)
	if !ok {
		return 0, invalid("Поле «%s»: сумма слишком велика.", label)
	}
	cents, ok := new(big.Int).SetString(fraction[:2], 10)
	if !ok {
		return 0, invalid("Поле «%s»: сумма слишком велика.", label)
	}
	amount.Mul(amount, big.NewInt(100))
	amount.Add(amount, cents)
	if !amount.IsInt64() {
		return 0, invalid("Поле «%s»: сумма слишком велика.", label)
	}
	return amount.Int64(), nil
}

func parsePositiveInt(value, label string) (int64, error) {
	text := strings.TrimSpace(value)
	if text == "" || !intRE.MatchString(text) {
		return 0, invalid("Поле «%s»: укажите целое число больше нуля.", label)
	}
	number, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, invalid("Поле «%s»: слишком большое число.", label)
	}
	if number < 1 {
		return 0, invalid("Поле «%s»: укажите целое число больше нуля.", label)
	}
	return number, nil
}

func parseProduct(value string, products []Product) (int64, error) {
	text := strings.TrimSpace(value)
	if !intRE.MatchString(text) {
		return 0, invalid("Выберите существующий товар.")
	}
	productID, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, invalid("Выберите существующий товар.")
	}
	for _, product := range products {
		if product.ID == productID {
			return productID, nil
		}
	}
	return 0, invalid("Выберите существующий товар.")
}

func parseMarket(value string) (string, error) {
	text := strings.TrimSpace(value)
	if text != marketOzon && text != marketWB {
		return "", invalid("Укажите площадку Ozon или WB.")
	}
	return text, nil
}

func parseSaleID(value string) *int64 {
	text := strings.TrimSpace(value)
	if !intRE.MatchString(text) {
		return nil
	}
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return nil
	}
	return &id
}

// readForm повторяет разбор формы app.py: размер берётся из Content-Length,
// тело читается ровно этой длины, затем проверяется UTF-8 и url-кодирование.
func readForm(r *http.Request) (url.Values, error) {
	lengthHeader := r.Header.Get("Content-Length")
	if lengthHeader == "" {
		return nil, invalid("Не указан размер формы.")
	}
	length, err := strconv.ParseInt(lengthHeader, 10, 64)
	if err != nil || length < 0 {
		return nil, invalid("Неверный размер формы.")
	}
	var raw []byte
	if length > 0 {
		raw, err = io.ReadAll(io.LimitReader(r.Body, length))
		if err != nil {
			return nil, invalid("Неверный размер формы.")
		}
	}
	if !utf8.Valid(raw) {
		return nil, invalid("Форма должна быть в кодировке UTF-8.")
	}
	values, _ := url.ParseQuery(string(raw))
	return values, nil
}

func (s *server) writeHTML(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if _, err := io.WriteString(w, body); err != nil {
		log.Printf("expim: запись ответа: %v", err)
	}
}

func (s *server) writeSimpleError(w http.ResponseWriter, status int, message string) {
	page, err := renderErrorPage(message)
	if err != nil {
		log.Printf("expim: шаблон страницы ошибки: %v", err)
		http.Error(w, "Внутренняя ошибка сервера.", http.StatusInternalServerError)
		return
	}
	s.writeHTML(w, status, page)
}

func (s *server) writeError(w http.ResponseWriter, err error) {
	var vErr *ValidationError
	if errors.As(err, &vErr) {
		s.writeSimpleError(w, http.StatusBadRequest, vErr.Message)
		return
	}
	log.Printf("expim: ошибка запроса: %v", err)
	s.writeSimpleError(w, http.StatusInternalServerError, "Внутренняя ошибка сервера.")
}

func renderErrorPage(message string) (string, error) {
	var buf bytes.Buffer
	if err := pageTemplate.Execute(&buf, pageView{SimpleError: true, Error: message}); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func reportURL(start, end string, saleID *int64) string {
	result := "/?start=" + url.QueryEscape(start) + "&end=" + url.QueryEscape(end)
	if saleID != nil {
		result += "&sale_id=" + strconv.FormatInt(*saleID, 10)
	}
	return result
}

func moneyText(v *big.Int) string {
	if v == nil {
		v = new(big.Int)
	}
	sign := ""
	if v.Sign() < 0 {
		sign = "-"
	}
	rubles, cents := new(big.Int), new(big.Int)
	rubles.QuoRem(new(big.Int).Abs(v), big.NewInt(100), cents)
	return fmt.Sprintf("%s%s,%02d ₽", sign, groupThousands(rubles.String()), cents.Int64())
}

func groupThousands(digits string) string {
	n := len(digits)
	if n <= 3 {
		return digits
	}
	var b strings.Builder
	first := n % 3
	if first > 0 {
		b.WriteString(digits[:first])
	}
	for i := first; i < n; i += 3 {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(digits[i : i+3])
	}
	return b.String()
}

func marginText(item Finance) string {
	revenue := item.Revenue
	if revenue == nil || revenue.Sign() == 0 {
		return "—"
	}
	profit := item.Profit
	if profit == nil {
		profit = new(big.Int)
	}
	// Переводим долю в сотые доли процента: profit * 10000 / revenue.
	numerator := new(big.Int).Mul(profit, big.NewInt(10000))
	sign := ""
	if numerator.Sign() < 0 {
		sign = "-"
		numerator.Neg(numerator)
	}
	hundredths, remainder := new(big.Int), new(big.Int)
	hundredths.QuoRem(numerator, revenue, remainder)
	if cmp := new(big.Int).Lsh(remainder, 1).Cmp(revenue); cmp > 0 || (cmp == 0 && hundredths.Bit(0) == 1) {
		hundredths.Add(hundredths, big.NewInt(1))
	}
	whole, fraction := new(big.Int), new(big.Int)
	whole.QuoRem(hundredths, big.NewInt(100), fraction)
	return fmt.Sprintf("%s%s,%02d%%", sign, whole.String(), fraction.Int64())
}

func productLabel(names map[int64]string, productID int64) string {
	if name, ok := names[productID]; ok {
		return name
	}
	return fmt.Sprintf("Товар %d", productID)
}

type totalView struct {
	Profit, Margin, StockValue string
	Revenue, Cogs, Fees, Costs string
}

type breakdownRow struct {
	Label                   string
	Profit, Margin, Revenue string
	Cogs, Fees, Costs       string
}

type stockRow struct {
	Name, Qty, Value string
}

type receiptRow struct {
	ID            int64
	Date, Product string
	Qty           int64
	UnitCost      string
}

type saleRow struct {
	ID                               int64
	Date, Product                    string
	Market                           string
	Qty                              int64
	UnitPrice, Revenue, Link, Action string
}

type allocationRow struct {
	ReceiptID int64
	Date      string
	Qty       int64
	UnitCost  string
	Sum       string
}

type saleDetailView struct {
	ID                                        int64
	Date, Product, Market                     string
	Qty                                       int64
	UnitPrice, Revenue, Commission, Logistics string
	Advertising, Cogs                         string
	Allocations                               []allocationRow
}

type optionView struct {
	ID   int64
	Name string
}

type pageView struct {
	SimpleError    bool
	Error          string
	Start, End     string
	Total          totalView
	Products       []breakdownRow
	Markets        []breakdownRow
	StockRows      []stockRow
	TotalQty       string
	TotalValue     string
	Receipts       []receiptRow
	Sales          []saleRow
	Selected       *saleDetailView
	ProductOptions []optionView
}

func financeRow(label string, item Finance) breakdownRow {
	return breakdownRow{
		Label:   label,
		Profit:  moneyText(item.Profit),
		Margin:  marginText(item),
		Revenue: moneyText(item.Revenue),
		Cogs:    moneyText(item.Cogs),
		Fees:    moneyText(item.Fees),
		Costs:   moneyText(item.Costs),
	}
}

func (s *server) buildReportPage(start, end, errorMessage string, saleID *int64) (string, error) {
	var report *ReportData
	var products []Product
	var err error
	if start == "" && end == "" {
		report, products, start, end, err = loadReportSnapshotWithPeriod(s.dbPath, start, end, true)
	} else {
		report, products, err = loadReportSnapshot(s.dbPath, start, end)
	}
	if err != nil {
		return "", err
	}
	names := make(map[int64]string, len(products))
	options := make([]optionView, 0, len(products))
	for _, product := range products {
		names[product.ID] = product.Name
		options = append(options, optionView{ID: product.ID, Name: product.Name})
	}

	var selected *Sale
	if saleID != nil {
		for i := range report.Sales {
			if report.Sales[i].ID == *saleID {
				selected = &report.Sales[i]
				break
			}
		}
	}

	// Стоимость и количество запасов на конец периода — по всем товарам.
	totalQty := new(big.Int)
	totalValue := new(big.Int)
	stockRows := make([]stockRow, 0, len(products))
	for _, product := range products {
		position, ok := report.Stock[product.ID]
		qty := new(big.Int)
		value := new(big.Int)
		if ok {
			if position.Qty != nil {
				qty.Set(position.Qty)
			}
			if position.Value != nil {
				value.Set(position.Value)
			}
		}
		totalQty.Add(totalQty, qty)
		totalValue.Add(totalValue, value)
		stockRows = append(stockRows, stockRow{
			Name:  product.Name,
			Qty:   qty.String(),
			Value: moneyText(value),
		})
	}

	view := pageView{
		Error:          errorMessage,
		Start:          start,
		End:            end,
		TotalQty:       totalQty.String(),
		TotalValue:     moneyText(totalValue),
		StockRows:      stockRows,
		ProductOptions: options,
		Total: totalView{
			Profit:     moneyText(report.Total.Profit),
			Margin:     marginText(report.Total),
			StockValue: moneyText(totalValue),
			Revenue:    moneyText(report.Total.Revenue),
			Cogs:       moneyText(report.Total.Cogs),
			Fees:       moneyText(report.Total.Fees),
			Costs:      moneyText(report.Total.Costs),
		},
	}

	productIDs := make([]int64, 0, len(report.ByProduct))
	for id := range report.ByProduct {
		productIDs = append(productIDs, id)
	}
	sort.Slice(productIDs, func(i, j int) bool { return productIDs[i] < productIDs[j] })
	for _, id := range productIDs {
		view.Products = append(view.Products, financeRow(productLabel(names, id), report.ByProduct[id]))
	}

	markets := make([]string, 0, len(report.ByMarket))
	for market := range report.ByMarket {
		markets = append(markets, market)
	}
	sort.Strings(markets)
	for _, market := range markets {
		view.Markets = append(view.Markets, financeRow(market, report.ByMarket[market]))
	}

	for _, receipt := range report.Receipts {
		view.Receipts = append(view.Receipts, receiptRow{
			ID:       receipt.ID,
			Date:     receipt.Date,
			Product:  productLabel(names, receipt.ProductID),
			Qty:      receipt.Qty,
			UnitCost: moneyText(big.NewInt(receipt.UnitCost)),
		})
	}

	for _, sale := range report.Sales {
		isSelected := selected != nil && sale.ID == selected.ID
		var linkSaleID *int64
		if !isSelected {
			id := sale.ID
			linkSaleID = &id
		}
		action := "Детали"
		if isSelected {
			action = "Скрыть"
		}
		view.Sales = append(view.Sales, saleRow{
			ID:        sale.ID,
			Date:      sale.Date,
			Product:   productLabel(names, sale.ProductID),
			Market:    sale.Market,
			Qty:       sale.Qty,
			UnitPrice: moneyText(big.NewInt(sale.UnitPrice)),
			Revenue:   moneyText(sale.Revenue),
			Link:      reportURL(start, end, linkSaleID),
			Action:    action,
		})
	}

	if selected != nil {
		detail := &saleDetailView{
			ID:          selected.ID,
			Date:        selected.Date,
			Product:     productLabel(names, selected.ProductID),
			Market:      selected.Market,
			Qty:         selected.Qty,
			UnitPrice:   moneyText(big.NewInt(selected.UnitPrice)),
			Revenue:     moneyText(selected.Revenue),
			Commission:  moneyText(big.NewInt(selected.Commission)),
			Logistics:   moneyText(big.NewInt(selected.Logistics)),
			Advertising: moneyText(big.NewInt(selected.Advertising)),
			Cogs:        moneyText(selected.Cogs),
		}
		for _, allocation := range selected.Allocations {
			sum := new(big.Int).Mul(big.NewInt(allocation.Qty), big.NewInt(allocation.UnitCost))
			detail.Allocations = append(detail.Allocations, allocationRow{
				ReceiptID: allocation.ReceiptID,
				Date:      allocation.Date,
				Qty:       allocation.Qty,
				UnitCost:  moneyText(big.NewInt(allocation.UnitCost)),
				Sum:       moneyText(sum),
			})
		}
		view.Selected = detail
	}

	var buf bytes.Buffer
	if err := pageTemplate.Execute(&buf, view); err != nil {
		return "", err
	}
	return buf.String(), nil
}
