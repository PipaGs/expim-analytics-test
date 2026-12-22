SELECT
    s.id AS id,
    s.date AS date,
    s.product_id AS product_id,
    s.market AS market,
    s.qty AS qty,
    s.unit_price AS unit_price,
    s.qty * s.unit_price AS revenue,
    e.commission AS commission,
    e.logistics AS logistics,
    e.advertising AS advertising
FROM sales AS s
JOIN sale_expenses AS e ON e.sale_id = s.id
WHERE s.date >= :start AND s.date <= :end
ORDER BY s.date, s.id;
