package main

import (
	"fmt"
	"math"
	"math/big"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func newTestDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "expim.sqlite")
	if err := InitDB(path); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	return path
}

// snapshotDB returns a stable text dump of all tables, including row order.
func snapshotDB(t *testing.T, path string) string {
	t.Helper()
	db, err := openDB(path)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()
	var b strings.Builder
	for _, table := range []string{"products", "receipts", "sales", "sale_expenses"} {
		rows, err := db.Query("SELECT * FROM " + table + " ORDER BY 1")
		if err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatalf("snapshot columns %s: %v", table, err)
		}
		for rows.Next() {
			values := make([]any, len(cols))
			pointers := make([]any, len(cols))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				rows.Close()
				t.Fatalf("snapshot scan %s: %v", table, err)
			}
			fmt.Fprintf(&b, "%s: %v\n", table, values)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatalf("snapshot rows %s: %v", table, err)
		}
		rows.Close()
	}
	return b.String()
}

func bigString(v *big.Int) string {
	if v == nil {
		return "<nil>"
	}
	return v.String()
}

// reportSignature is a canonical dump of a report, used to prove that failed
// operations do not change any visible report value.
func reportSignature(r *ReportData) string {
	var b strings.Builder
	writeFinance := func(prefix string, f Finance) {
		fmt.Fprintf(&b, "%s=%s/%s/%s/%s/%s\n", prefix,
			bigString(f.Revenue), bigString(f.Cogs), bigString(f.Fees),
			bigString(f.Costs), bigString(f.Profit))
	}
	writeFinance("total", r.Total)
	productIDs := make([]int64, 0, len(r.ByProduct))
	for id := range r.ByProduct {
		productIDs = append(productIDs, id)
	}
	sort.Slice(productIDs, func(i, j int) bool { return productIDs[i] < productIDs[j] })
	for _, id := range productIDs {
		writeFinance(fmt.Sprintf("product[%d]", id), r.ByProduct[id])
	}
	markets := make([]string, 0, len(r.ByMarket))
	for market := range r.ByMarket {
		markets = append(markets, market)
	}
	sort.Strings(markets)
	for _, market := range markets {
		writeFinance(fmt.Sprintf("market[%s]", market), r.ByMarket[market])
	}
	stockIDs := make([]int64, 0, len(r.Stock))
	for id := range r.Stock {
		stockIDs = append(stockIDs, id)
	}
	sort.Slice(stockIDs, func(i, j int) bool { return stockIDs[i] < stockIDs[j] })
	for _, id := range stockIDs {
		s := r.Stock[id]
		fmt.Fprintf(&b, "stock[%d]=%s/%s\n", id, bigString(s.Qty), bigString(s.Value))
	}
	for _, receipt := range r.Receipts {
		fmt.Fprintf(&b, "receipt=%+v\n", receipt)
	}
	for _, sale := range r.Sales {
		fmt.Fprintf(&b, "sale=%d/%s/%d/%s/%d/%d/%s/%s/%d/%d/%d\n",
			sale.ID, sale.Date, sale.ProductID, sale.Market, sale.Qty, sale.UnitPrice,
			bigString(sale.Revenue), bigString(sale.Cogs),
			sale.Commission, sale.Logistics, sale.Advertising)
		for _, a := range sale.Allocations {
			fmt.Fprintf(&b, "  allocation=%+v\n", a)
		}
	}
	return b.String()
}

func assertFinance(t *testing.T, label string, got Finance, revenue, cogs, fees, costs, profit int64) {
	t.Helper()
	checks := []struct {
		name string
		got  *big.Int
		want int64
	}{
		{"revenue", got.Revenue, revenue},
		{"cogs", got.Cogs, cogs},
		{"fees", got.Fees, fees},
		{"costs", got.Costs, costs},
		{"profit", got.Profit, profit},
	}
	for _, c := range checks {
		if c.got == nil || c.got.Cmp(big.NewInt(c.want)) != 0 {
			t.Errorf("%s.%s = %s, want %d", label, c.name, bigString(c.got), c.want)
		}
	}
}

func assertStock(t *testing.T, label string, got Stock, qty, value int64) {
	t.Helper()
	if got.Qty == nil || got.Qty.Cmp(big.NewInt(qty)) != 0 {
		t.Errorf("%s.qty = %s, want %d", label, bigString(got.Qty), qty)
	}
	if got.Value == nil || got.Value.Cmp(big.NewInt(value)) != 0 {
		t.Errorf("%s.value = %s, want %d", label, bigString(got.Value), value)
	}
}

func saleByID(t *testing.T, r *ReportData, id int64) Sale {
	t.Helper()
	for _, sale := range r.Sales {
		if sale.ID == id {
			return sale
		}
	}
	t.Fatalf("продажа %d не найдена", id)
	return Sale{}
}

func saleIDs(r *ReportData) []int64 {
	ids := make([]int64, 0, len(r.Sales))
	for _, sale := range r.Sales {
		ids = append(ids, sale.ID)
	}
	return ids
}

func mustReport(t *testing.T, path, start, end string) *ReportData {
	t.Helper()
	r, err := Report(path, start, end)
	if err != nil {
		t.Fatalf("Report(%s, %s): %v", start, end, err)
	}
	return r
}

func mustReceipt(t *testing.T, path, date string, productID, qty, unitCost int64) int64 {
	t.Helper()
	id, err := AddReceipt(path, date, productID, qty, unitCost)
	if err != nil {
		t.Fatalf("AddReceipt(%s, %d, %d, %d): %v", date, productID, qty, unitCost, err)
	}
	return id
}

func mustSale(t *testing.T, path, date string, productID int64, market string, qty, unitPrice, commission, logistics, advertising int64) int64 {
	t.Helper()
	id, err := AddSale(path, date, productID, market, qty, unitPrice, commission, logistics, advertising)
	if err != nil {
		t.Fatalf("AddSale: %v", err)
	}
	return id
}

func TestSeededFIFO(t *testing.T) {
	path := newTestDB(t)
	r := mustReport(t, path, "2026-12-01", "2026-12-07")

	assertFinance(t, "total", r.Total, 690000, 400000, 129000, 529000, 161000)
	assertFinance(t, "product[1]", r.ByProduct[1], 450000, 280000, 85000, 365000, 85000)
	assertFinance(t, "product[2]", r.ByProduct[2], 240000, 120000, 44000, 164000, 76000)
	if len(r.ByProduct) != 2 {
		t.Errorf("len(ByProduct) = %d, want 2", len(r.ByProduct))
	}
	assertFinance(t, "market[Ozon]", r.ByMarket["Ozon"], 540000, 300000, 99000, 399000, 141000)
	assertFinance(t, "market[WB]", r.ByMarket["WB"], 150000, 100000, 30000, 130000, 20000)
	if len(r.ByMarket) != 2 {
		t.Errorf("len(ByMarket) = %d, want 2", len(r.ByMarket))
	}
	assertStock(t, "stock[1]", r.Stock[1], 1, 100000)
	assertStock(t, "stock[2]", r.Stock[2], 3, 180000)
	if len(r.Stock) != 2 {
		t.Errorf("len(Stock) = %d, want 2", len(r.Stock))
	}
	wantReceipts := []Receipt{
		{ID: 1, Date: "2026-12-01", ProductID: 1, Qty: 1, UnitCost: 80000},
		{ID: 2, Date: "2026-12-03", ProductID: 1, Qty: 3, UnitCost: 100000},
		{ID: 3, Date: "2026-12-04", ProductID: 2, Qty: 5, UnitCost: 60000},
	}
	if !reflect.DeepEqual(r.Receipts, wantReceipts) {
		t.Errorf("Receipts = %+v, want %+v", r.Receipts, wantReceipts)
	}
	if ids := saleIDs(r); !reflect.DeepEqual(ids, []int64{1, 2, 3}) {
		t.Errorf("sale ids = %v, want [1 2 3]", ids)
	}
	sale1 := saleByID(t, r, 1)
	if sale1.Date != "2026-12-05" || sale1.ProductID != 1 || sale1.Market != "Ozon" || sale1.Qty != 2 || sale1.UnitPrice != 150000 {
		t.Errorf("sale1 fields = %+v", sale1)
	}
	if sale1.Revenue.Cmp(big.NewInt(300000)) != 0 || sale1.Cogs.Cmp(big.NewInt(180000)) != 0 ||
		sale1.Commission != 30000 || sale1.Logistics != 10000 || sale1.Advertising != 15000 {
		t.Errorf("sale1 amounts = revenue %s cogs %s commission %d logistics %d advertising %d",
			bigString(sale1.Revenue), bigString(sale1.Cogs), sale1.Commission, sale1.Logistics, sale1.Advertising)
	}
	wantAlloc1 := []Allocation{
		{ReceiptID: 1, Date: "2026-12-01", Qty: 1, UnitCost: 80000},
		{ReceiptID: 2, Date: "2026-12-03", Qty: 1, UnitCost: 100000},
	}
	if !reflect.DeepEqual(sale1.Allocations, wantAlloc1) {
		t.Errorf("sale1 allocations = %+v, want %+v", sale1.Allocations, wantAlloc1)
	}
	sale2 := saleByID(t, r, 2)
	if sale2.Revenue.Cmp(big.NewInt(150000)) != 0 || sale2.Cogs.Cmp(big.NewInt(100000)) != 0 ||
		sale2.Commission != 15000 || sale2.Logistics != 5000 || sale2.Advertising != 10000 {
		t.Errorf("sale2 amounts = revenue %s cogs %s commission %d logistics %d advertising %d",
			bigString(sale2.Revenue), bigString(sale2.Cogs), sale2.Commission, sale2.Logistics, sale2.Advertising)
	}
	wantAlloc2 := []Allocation{{ReceiptID: 2, Date: "2026-12-03", Qty: 1, UnitCost: 100000}}
	if !reflect.DeepEqual(sale2.Allocations, wantAlloc2) {
		t.Errorf("sale2 allocations = %+v, want %+v", sale2.Allocations, wantAlloc2)
	}
	sale3 := saleByID(t, r, 3)
	if sale3.Revenue.Cmp(big.NewInt(240000)) != 0 || sale3.Cogs.Cmp(big.NewInt(120000)) != 0 ||
		sale3.Commission != 24000 || sale3.Logistics != 12000 || sale3.Advertising != 8000 {
		t.Errorf("sale3 amounts = revenue %s cogs %s commission %d logistics %d advertising %d",
			bigString(sale3.Revenue), bigString(sale3.Cogs), sale3.Commission, sale3.Logistics, sale3.Advertising)
	}
	wantAlloc3 := []Allocation{{ReceiptID: 3, Date: "2026-12-04", Qty: 2, UnitCost: 60000}}
	if !reflect.DeepEqual(sale3.Allocations, wantAlloc3) {
		t.Errorf("sale3 allocations = %+v, want %+v", sale3.Allocations, wantAlloc3)
	}

	products, err := ListProducts(path)
	if err != nil {
		t.Fatalf("ListProducts: %v", err)
	}
	wantProducts := []Product{{ID: 1, Name: "Товар А"}, {ID: 2, Name: "Товар Б"}}
	if !reflect.DeepEqual(products, wantProducts) {
		t.Errorf("ListProducts = %+v, want %+v", products, wantProducts)
	}
	first, last, err := DateBounds(path)
	if err != nil {
		t.Fatalf("DateBounds: %v", err)
	}
	if first != "2026-12-01" || last != "2026-12-07" {
		t.Errorf("DateBounds = (%q, %q), want (2026-12-01, 2026-12-07)", first, last)
	}
}

func TestPeriodKeepsFIFOHistory(t *testing.T) {
	path := newTestDB(t)
	r := mustReport(t, path, "2026-12-06", "2026-12-07")
	if r.Total.Revenue.Cmp(big.NewInt(390000)) != 0 || r.Total.Cogs.Cmp(big.NewInt(220000)) != 0 || r.Total.Profit.Cmp(big.NewInt(96000)) != 0 {
		t.Errorf("total = revenue %s cogs %s profit %s", bigString(r.Total.Revenue), bigString(r.Total.Cogs), bigString(r.Total.Profit))
	}
	assertFinance(t, "total", r.Total, 390000, 220000, 74000, 294000, 96000)
	if ids := saleIDs(r); !reflect.DeepEqual(ids, []int64{2, 3}) {
		t.Errorf("sale ids = %v, want [2 3]", ids)
	}
	if len(r.Receipts) != 0 {
		t.Errorf("Receipts = %+v, want none in period", r.Receipts)
	}
	early := mustReport(t, path, "2026-12-01", "2026-12-05")
	assertStock(t, "early stock[1]", early.Stock[1], 2, 200000)
	assertStock(t, "early stock[2]", early.Stock[2], 5, 300000)
	if ids := saleIDs(early); !reflect.DeepEqual(ids, []int64{1}) {
		t.Errorf("early sale ids = %v, want [1]", ids)
	}
}

func TestBackdateAndAtomicRejection(t *testing.T) {
	path := newTestDB(t)
	if id := mustReceipt(t, path, "2026-12-02", 1, 1, 90000); id != 4 {
		t.Fatalf("AddReceipt id = %d, want 4", id)
	}
	r := mustReport(t, path, "2026-12-01", "2026-12-07")
	assertFinance(t, "total after backdate", r.Total, 690000, 390000, 129000, 519000, 171000)
	assertStock(t, "stock[1]", r.Stock[1], 2, 200000)
	assertStock(t, "stock[2]", r.Stock[2], 3, 180000)
	if s := saleByID(t, r, 1); s.Cogs.Cmp(big.NewInt(170000)) != 0 {
		t.Errorf("sale1 cogs = %s, want 170000", bigString(s.Cogs))
	}

	before := snapshotDB(t, path)
	if _, err := AddSale(path, "2026-12-05", 1, "WB", 3, 150000, 0, 0, 0); err == nil {
		t.Fatal("AddSale с дефицитом прошла, ожидалась ошибка")
	}
	if after := snapshotDB(t, path); after != before {
		t.Errorf("БД изменилась после отказа\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if sigAfter := reportSignature(mustReport(t, path, "2026-12-01", "2026-12-07")); sigAfter != reportSignature(r) {
		t.Errorf("Отчёт изменился после отказа\nbefore:\n%s\nafter:\n%s", reportSignature(r), sigAfter)
	}

	if id := mustSale(t, path, "2026-12-05", 1, "WB", 2, 150000, 0, 0, 0); id != 4 {
		t.Fatalf("AddSale id = %d, want 4", id)
	}
	r = mustReport(t, path, "2026-12-01", "2026-12-07")
	assertFinance(t, "total after M3", r.Total, 990000, 590000, 129000, 719000, 271000)
	assertStock(t, "stock[1] after M3", r.Stock[1], 0, 0)
	assertStock(t, "stock[2] after M3", r.Stock[2], 3, 180000)
	if s := saleByID(t, r, 1); s.Cogs.Cmp(big.NewInt(170000)) != 0 {
		t.Errorf("sale1 cogs = %s, want 170000", bigString(s.Cogs))
	}
	newSale := saleByID(t, r, 4)
	if newSale.Cogs.Cmp(big.NewInt(200000)) != 0 {
		t.Errorf("sale4 cogs = %s, want 200000", bigString(newSale.Cogs))
	}
	if newSale.Commission != 0 || newSale.Logistics != 0 || newSale.Advertising != 0 {
		t.Errorf("sale4 expenses = %d/%d/%d, want 0/0/0", newSale.Commission, newSale.Logistics, newSale.Advertising)
	}
	wantNewAlloc := []Allocation{{ReceiptID: 2, Date: "2026-12-03", Qty: 2, UnitCost: 100000}}
	if !reflect.DeepEqual(newSale.Allocations, wantNewAlloc) {
		t.Errorf("sale4 allocations = %+v, want %+v", newSale.Allocations, wantNewAlloc)
	}
	afterM3 := snapshotDB(t, path)
	if err := InitDB(path); err != nil {
		t.Fatalf("повторный InitDB: %v", err)
	}
	if after := snapshotDB(t, path); after != afterM3 {
		t.Errorf("повторный InitDB изменил данные\nbefore:\n%s\nafter:\n%s", afterM3, after)
	}

	orderDB := newTestDB(t)
	if id := mustReceipt(t, orderDB, "2026-12-04", 2, 1, 70000); id != 4 {
		t.Fatalf("order AddReceipt id = %d, want 4", id)
	}
	if id := mustReceipt(t, orderDB, "2026-12-06", 2, 2, 60000); id != 5 {
		t.Fatalf("order AddReceipt id = %d, want 5", id)
	}
	if id := mustSale(t, orderDB, "2026-12-04", 2, "Ozon", 6, 120000, 0, 0, 0); id != 4 {
		t.Fatalf("order AddSale id = %d, want 4", id)
	}
	r = mustReport(t, orderDB, "2026-12-01", "2026-12-07")
	sameDay := saleByID(t, r, 4)
	type pair struct{ qty, unitCost int64 }
	sameDayPairs := make([]pair, 0, len(sameDay.Allocations))
	for _, a := range sameDay.Allocations {
		sameDayPairs = append(sameDayPairs, pair{a.Qty, a.UnitCost})
	}
	wantPairs := []pair{{5, 60000}, {1, 70000}}
	if !reflect.DeepEqual(sameDayPairs, wantPairs) {
		t.Errorf("same-day allocations = %v, want %v", sameDayPairs, wantPairs)
	}

	before = snapshotDB(t, orderDB)
	beforeReport := mustReport(t, orderDB, "2026-12-01", "2026-12-07")
	if _, err := AddSale(orderDB, "2026-11-30", 1, "Ozon", 1, 150000, 0, 0, 0); err == nil {
		t.Fatal("AddSale с дефицитом в прошлом прошла, ожидалась ошибка")
	}
	if after := snapshotDB(t, orderDB); after != before {
		t.Errorf("БД order изменилась после отказа\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if sigAfter := reportSignature(mustReport(t, orderDB, "2026-12-01", "2026-12-07")); sigAfter != reportSignature(beforeReport) {
		t.Errorf("Отчёт order изменился после отказа\nbefore:\n%s\nafter:\n%s", reportSignature(beforeReport), sigAfter)
	}

	invalidReceipts := []struct {
		date      string
		productID int64
		qty       int64
		unitCost  int64
	}{
		{"2026-02-30", 2, 1, 60000},
		{"2026-12-08", 99, 1, 60000},
		{"2026-12-08", 2, 0, 60000},
		{"2026-12-08", 2, 1, -1},
		{"2026-12-08", 0, 1, 60000},
		{"2026-12-8", 2, 1, 60000},
		{"2026-13-01", 2, 1, 60000},
	}
	for _, tc := range invalidReceipts {
		t.Run(fmt.Sprintf("receipt_%s_%d_%d_%d", tc.date, tc.productID, tc.qty, tc.unitCost), func(t *testing.T) {
			if _, err := AddReceipt(orderDB, tc.date, tc.productID, tc.qty, tc.unitCost); err == nil {
				t.Fatalf("AddReceipt(%+v) прошёл, ожидалась ошибка", tc)
			}
			if after := snapshotDB(t, orderDB); after != before {
				t.Errorf("БД изменилась после невалидного поступления")
			}
		})
	}
	invalidSales := []struct {
		date        string
		productID   int64
		market      string
		qty         int64
		unitPrice   int64
		commission  int64
		logistics   int64
		advertising int64
	}{
		{"2026-12-08", 2, "Yandex", 1, 120000, 0, 0, 0},
		{"2026-12-08", 2, "Ozon", 1, 120000, 0, 0, -1},
		{"2026-12-08", 2, "Ozon", 0, 120000, 0, 0, 0},
		{"2026-12-08", 2, "Ozon", -1, 120000, 0, 0, 0},
		{"2026-12-08", 2, "Ozon", 1, -1, 0, 0, 0},
		{"2026-12-08", 2, "Ozon", 1, 120000, -1, 0, 0},
		{"2026-12-08", 2, "Ozon", 1, 120000, 0, -1, 0},
		{"2026-12-08", 99, "Ozon", 1, 120000, 0, 0, 0},
		{"2026-02-30", 2, "Ozon", 1, 120000, 0, 0, 0},
	}
	for _, tc := range invalidSales {
		t.Run(fmt.Sprintf("sale_%s_%d_%s_%d_%d_%d_%d_%d", tc.date, tc.productID, tc.market, tc.qty, tc.unitPrice, tc.commission, tc.logistics, tc.advertising), func(t *testing.T) {
			if _, err := AddSale(orderDB, tc.date, tc.productID, tc.market, tc.qty, tc.unitPrice, tc.commission, tc.logistics, tc.advertising); err == nil {
				t.Fatalf("AddSale(%+v) прошёл, ожидалась ошибка", tc)
			}
			if after := snapshotDB(t, orderDB); after != before {
				t.Errorf("БД изменилась после невалидной продажи")
			}
		})
	}

	// qty=2 и unit_price=2**62 помещаются в INTEGER, а их произведение (2**63) — уже нет.
	overflowDB := newTestDB(t)
	overflowBefore := snapshotDB(t, overflowDB)
	overflowBeforeReport := mustReport(t, overflowDB, "2026-12-01", "2026-12-07")
	if _, err := AddSale(overflowDB, "2026-12-05", 2, "Ozon", 2, 1<<62, 0, 0, 0); err == nil {
		t.Fatal("AddSale с переполнением qty*unit_price прошла, ожидалась ошибка")
	}
	if after := snapshotDB(t, overflowDB); after != overflowBefore {
		t.Errorf("БД overflow изменилась после отказа\nbefore:\n%s\nafter:\n%s", overflowBefore, after)
	}
	if sigAfter := reportSignature(mustReport(t, overflowDB, "2026-12-01", "2026-12-07")); sigAfter != reportSignature(overflowBeforeReport) {
		t.Errorf("Отчёт overflow изменился после отказа")
	}
	if _, err := Report(orderDB, "2026-12-07", "2026-12-01"); err == nil {
		t.Fatal("Report с start > end прошёл, ожидалась ошибка")
	}
}

// TestDerivedTotalsUseBigInt checks that sums, stock and profit are not limited
// by int64 even though each individual SQLite integer value fits into int64.
func TestDerivedTotalsUseBigInt(t *testing.T) {
	path := newTestDB(t)
	maxInt := big.NewInt(math.MaxInt64)
	twoMax := new(big.Int).Add(maxInt, maxInt)

	// Новая партия товара Б: 2 шт. по MaxInt64 копеек. Стоимость запасов
	// товара Б (180000 + 2*MaxInt64) не помещается в int64.
	id := mustReceipt(t, path, "2026-12-09", 2, 2, math.MaxInt64)
	if id != 4 {
		t.Fatalf("AddReceipt id = %d, want 4", id)
	}
	// Нулевая себестоимость партии товара А, чтобы две продажи ниже могли
	// пройти полностью и каждая имела корректную сумму в int64.
	id = mustReceipt(t, path, "2026-12-09", 1, 2, 0)
	if id != 5 {
		t.Fatalf("AddReceipt id = %d, want 5", id)
	}
	if id = mustSale(t, path, "2026-12-09", 1, "Ozon", 1, math.MaxInt64, 0, 0, 0); id != 4 {
		t.Fatalf("AddSale id = %d, want 4", id)
	}
	if id = mustSale(t, path, "2026-12-09", 1, "WB", 1, math.MaxInt64, 0, 0, 0); id != 5 {
		t.Fatalf("AddSale id = %d, want 5", id)
	}

	r := mustReport(t, path, "2026-12-01", "2026-12-09")
	if len(r.Sales) != 5 {
		t.Fatalf("len(Sales) = %d, want 5", len(r.Sales))
	}
	for _, s := range r.Sales {
		if s.ID <= 3 {
			continue
		}
		if s.Revenue.Cmp(maxInt) != 0 {
			t.Errorf("sale%d revenue = %s, want MaxInt64", s.ID, bigString(s.Revenue))
		}
	}

	// Итоги: выручка 690000 + 2*MaxInt64, FIFO 400000 + 100000 (партия 2
	// по 100000) + 0 (новая партия), расходы 129000.
	wantTotalRevenue := new(big.Int).Add(big.NewInt(690000), twoMax)
	wantTotalCogs := big.NewInt(500000)
	wantTotalFees := big.NewInt(129000)
	wantTotalCosts := new(big.Int).Add(wantTotalCogs, wantTotalFees)
	wantTotalProfit := new(big.Int).Sub(wantTotalRevenue, wantTotalCosts)
	assertBigFinance(t, "total", r.Total, wantTotalRevenue, wantTotalCogs, wantTotalFees, wantTotalCosts, wantTotalProfit)

	wantP1Revenue := new(big.Int).Add(big.NewInt(450000), twoMax)
	wantP1Cogs := big.NewInt(380000)
	wantP1Fees := big.NewInt(85000)
	wantP1Costs := new(big.Int).Add(wantP1Cogs, wantP1Fees)
	wantP1Profit := new(big.Int).Sub(wantP1Revenue, wantP1Costs)
	assertBigFinance(t, "product[1]", r.ByProduct[1], wantP1Revenue, wantP1Cogs, wantP1Fees, wantP1Costs, wantP1Profit)
	assertFinance(t, "product[2]", r.ByProduct[2], 240000, 120000, 44000, 164000, 76000)

	wantOzonRevenue := new(big.Int).Add(big.NewInt(540000), maxInt)
	wantOzonCogs := big.NewInt(400000)
	wantOzonFees := big.NewInt(99000)
	wantOzonCosts := new(big.Int).Add(wantOzonCogs, wantOzonFees)
	wantOzonProfit := new(big.Int).Sub(wantOzonRevenue, wantOzonCosts)
	assertBigFinance(t, "market[Ozon]", r.ByMarket["Ozon"], wantOzonRevenue, wantOzonCogs, wantOzonFees, wantOzonCosts, wantOzonProfit)

	wantWBRevenue := new(big.Int).Add(big.NewInt(150000), maxInt)
	wantWBCogs := big.NewInt(100000)
	wantWBFees := big.NewInt(30000)
	wantWBCosts := new(big.Int).Add(wantWBCogs, wantWBFees)
	wantWBProfit := new(big.Int).Sub(wantWBRevenue, wantWBCosts)
	assertBigFinance(t, "market[WB]", r.ByMarket["WB"], wantWBRevenue, wantWBCogs, wantWBFees, wantWBCosts, wantWBProfit)

	// Запасы: товар А — 1 шт. по 0; товар Б — 5 шт., стоимость 180000 + 2*MaxInt64.
	assertStockBig(t, "stock[1]", r.Stock[1], big.NewInt(1), big.NewInt(0))
	wantStock2 := new(big.Int).Add(big.NewInt(180000), twoMax)
	assertStockBig(t, "stock[2]", r.Stock[2], big.NewInt(5), wantStock2)
}

func assertBigFinance(t *testing.T, label string, got Finance, revenue, cogs, fees, costs, profit *big.Int) {
	t.Helper()
	checks := []struct {
		name string
		got  *big.Int
		want *big.Int
	}{
		{"revenue", got.Revenue, revenue},
		{"cogs", got.Cogs, cogs},
		{"fees", got.Fees, fees},
		{"costs", got.Costs, costs},
		{"profit", got.Profit, profit},
	}
	for _, c := range checks {
		if c.got == nil || c.got.Cmp(c.want) != 0 {
			t.Errorf("%s.%s = %s, want %s", label, c.name, bigString(c.got), c.want.String())
		}
	}
}

func assertStockBig(t *testing.T, label string, got Stock, qty, value *big.Int) {
	t.Helper()
	if got.Qty == nil || got.Qty.Cmp(qty) != 0 {
		t.Errorf("%s.qty = %s, want %s", label, bigString(got.Qty), qty.String())
	}
	if got.Value == nil || got.Value.Cmp(value) != 0 {
		t.Errorf("%s.value = %s, want %s", label, bigString(got.Value), value.String())
	}
}

func TestStoreValidationMessages(t *testing.T) {
	path := newTestDB(t)
	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"bad date format", func() error { _, err := AddReceipt(path, "2026-12-5", 1, 1, 100); return err }, "date: ожидается дата YYYY-MM-DD"},
		{"bad calendar date", func() error { _, err := AddReceipt(path, "2026-02-30", 1, 1, 100); return err }, "date: неверная календарная дата"},
		{"zero year", func() error { _, err := AddReceipt(path, "0000-01-01", 1, 1, 100); return err }, "date: неверная календарная дата"},
		{"missing product", func() error { _, err := AddReceipt(path, "2026-12-08", 99, 1, 100); return err }, "Товар 99 не найден"},
		{"bad product id", func() error { _, err := AddReceipt(path, "2026-12-08", 0, 1, 100); return err }, "product_id: допустимое значение от 1"},
		{"bad qty", func() error { _, err := AddReceipt(path, "2026-12-08", 1, 0, 100); return err }, "qty: допустимое значение от 1"},
		{"bad unit cost", func() error { _, err := AddReceipt(path, "2026-12-08", 1, 1, -1); return err }, "unit_cost: допустимое значение от 0"},
		{"bad market", func() error {
			_, err := AddSale(path, "2026-12-08", 1, "Yandex", 1, 100, 0, 0, 0)
			return err
		}, "market: допустимы Ozon или WB"},
		{"bad sale qty", func() error { _, err := AddSale(path, "2026-12-08", 1, "Ozon", 0, 100, 0, 0, 0); return err }, "qty: допустимое значение от 1"},
		{"bad unit price", func() error { _, err := AddSale(path, "2026-12-08", 1, "Ozon", 1, -1, 0, 0, 0); return err }, "unit_price: допустимое значение от 0"},
		{"bad commission", func() error { _, err := AddSale(path, "2026-12-08", 1, "Ozon", 1, 100, -1, 0, 0); return err }, "commission: допустимое значение от 0"},
		{"bad logistics", func() error { _, err := AddSale(path, "2026-12-08", 1, "Ozon", 1, 100, 0, -1, 0); return err }, "logistics: допустимое значение от 0"},
		{"bad advertising", func() error { _, err := AddSale(path, "2026-12-08", 1, "Ozon", 1, 100, 0, 0, -1); return err }, "advertising: допустимое значение от 0"},
		{"sale sum overflow", func() error { _, err := AddSale(path, "2026-12-08", 1, "Ozon", 2, 1<<62, 0, 0, 0); return err }, "Сумма продажи (количество × цена) превышает допустимый предел."},
		{"not enough stock", func() error { _, err := AddSale(path, "2026-12-08", 1, "Ozon", 100, 100, 0, 0, 0); return err }, "Недостаточно товара 1 для продажи 4 на 2026-12-08"},
		{"report start format", func() error { _, err := Report(path, "01.12.2026", "2026-12-07"); return err }, "start: ожидается дата YYYY-MM-DD"},
		{"report end calendar", func() error { _, err := Report(path, "2026-12-01", "2026-02-30"); return err }, "end: неверная календарная дата"},
		{"report order", func() error { _, err := Report(path, "2026-12-07", "2026-12-01"); return err }, "start не может быть позже end"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil {
				t.Fatalf("ожидалась ошибка %q, получено nil", tc.want)
			}
			if err.Error() != tc.want {
				t.Errorf("ошибка = %q, want %q", err.Error(), tc.want)
			}
		})
	}
}

func TestDateBoundsOnEmptyDB(t *testing.T) {
	path := newTestDB(t)
	db, err := openDB(path)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	for _, table := range []string{"sale_expenses", "sales", "receipts", "products"} {
		if _, err := db.Exec("DELETE FROM " + table); err != nil {
			db.Close()
			t.Fatalf("DELETE %s: %v", table, err)
		}
	}
	db.Close()
	first, last, err := DateBounds(path)
	if err != nil {
		t.Fatalf("DateBounds: %v", err)
	}
	if first != "" || last != "" {
		t.Errorf("DateBounds = (%q, %q), want empty strings", first, last)
	}
}
