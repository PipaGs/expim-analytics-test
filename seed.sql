INSERT INTO products (id, name) VALUES
    (1, 'Товар А'),
    (2, 'Товар Б');

INSERT INTO receipts (id, date, product_id, qty, unit_cost) VALUES
    (1, '2026-12-01', 1, 1, 80000),
    (2, '2026-12-03', 1, 3, 100000),
    (3, '2026-12-04', 2, 5, 60000);

INSERT INTO sales (id, date, product_id, market, qty, unit_price) VALUES
    (1, '2026-12-05', 1, 'Ozon', 2, 150000),
    (2, '2026-12-06', 1, 'WB', 1, 150000),
    (3, '2026-12-07', 2, 'Ozon', 2, 120000);

INSERT INTO sale_expenses (sale_id, commission, logistics, advertising) VALUES
    (1, 30000, 10000, 15000),
    (2, 15000, 5000, 10000),
    (3, 24000, 12000, 8000);
