PRAGMA foreign_keys = ON;

CREATE TABLE products (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL CHECK (length(trim(name)) > 0)
);

CREATE TABLE receipts (
    id INTEGER PRIMARY KEY,
    date TEXT NOT NULL CHECK (date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    product_id INTEGER NOT NULL REFERENCES products(id),
    qty INTEGER NOT NULL CHECK (qty > 0),
    unit_cost INTEGER NOT NULL CHECK (unit_cost >= 0)
);

CREATE TABLE sales (
    id INTEGER PRIMARY KEY,
    date TEXT NOT NULL CHECK (date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
    product_id INTEGER NOT NULL REFERENCES products(id),
    market TEXT NOT NULL CHECK (market IN ('Ozon', 'WB')),
    qty INTEGER NOT NULL CHECK (qty > 0),
    unit_price INTEGER NOT NULL CHECK (unit_price >= 0)
);

CREATE TABLE sale_expenses (
    sale_id INTEGER PRIMARY KEY REFERENCES sales(id),
    commission INTEGER NOT NULL CHECK (commission >= 0),
    logistics INTEGER NOT NULL CHECK (logistics >= 0),
    advertising INTEGER NOT NULL CHECK (advertising >= 0)
);
