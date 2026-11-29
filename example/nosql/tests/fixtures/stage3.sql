CREATE TABLE stage3_values(
    id INTEGER PRIMARY KEY,
    grp TEXT,
    n INTEGER,
    r REAL,
    s TEXT,
    b BLOB,
    nullable TEXT
);

INSERT INTO stage3_values VALUES
    (1, 'a', -2, 1.25, 'Alpha', x'0001FEFF', NULL),
    (2, 'a', 0, 2.0, 'beta', x'0011', 'present'),
    (3, 'b', 2, 3.5, 'Gamma', x'0022', NULL),
    (4, 'b', 4, -0.5, 'delta', x'0033', 'present'),
    (5, 'c', 6, 5.75, 'Epsilon', x'0044', NULL);

SELECT 'literal', NULL, 42, 3.5, 'hello', hex(x'0001FEFF');

SELECT 'storage', typeof(n), typeof(r), typeof(s), typeof(b), typeof(nullable)
FROM stage3_values WHERE id = 1;

SELECT 'case',
    CASE WHEN n < 0 THEN 'neg' WHEN n = 0 THEN 'zero' ELSE 'pos' END,
    coalesce(nullable, 'missing'),
    nullif(n, 2),
    CAST(s AS TEXT),
    upper(s)
FROM stage3_values WHERE id = 1;

SELECT 'scalar', abs(-7), length('abc'), hex(x'00FF'), min(3, 1, 2), max(3, 1, 2);

SELECT 'aggregate', count(*), sum(n), avg(n), min(n), max(n)
FROM stage3_values;

SELECT 'groups', grp, count(*), sum(n)
FROM stage3_values
GROUP BY grp
HAVING sum(n) >= 3
ORDER BY sum(n) DESC, grp;

SELECT DISTINCT grp FROM stage3_values ORDER BY grp;

SELECT id, n, n >= 1 AND n <= 3, n BETWEEN 1 AND 3
FROM stage3_values WHERE id = 3;

SELECT id, n, s
FROM stage3_values
WHERE n BETWEEN 1 AND 3;

SELECT id, n, s
FROM stage3_values
WHERE n BETWEEN 1 AND 3
ORDER BY n DESC, id;

SELECT id, n, s
FROM stage3_values
WHERE n BETWEEN 1 AND 3
ORDER BY n DESC, id
LIMIT 2 OFFSET 1;

UPDATE stage3_values SET n = n + 10, s = upper(s) WHERE id = 2
RETURNING id, n, s;

SELECT 'updated', id, n, s FROM stage3_values WHERE id = 2;

DELETE FROM stage3_values WHERE id = 4 RETURNING id, s;

SELECT 'remaining', group_concat(id, ',') FROM stage3_values;
