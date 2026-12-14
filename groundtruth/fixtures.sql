-- Every now() reads pinned_now(), the clock of the recorded run (schema.sql).
--
-- Data of the chat's reference set loaded by `chateval
-- freeze` into a disposable database after schema.sql. It can be loaded
-- again: it starts by emptying every table it fills.
--
-- House A, "Casa de campo" (Europe/Madrid): Salón and "Dormitorio dos"
-- indoors (a name with a number word), Jardín outdoors, one
-- sensor each. House B, "Loft" (America/New_York): Den and Yard, with values
-- that no reading or aggregate of house A can reach (refset.OtherValues:
-- temperatures 30.7 and 31.3 °C, humidity 90.7 and 95.3 %, weather 25.3 °C
-- and 85.3 %, battery 99 %, signal -40 dBm), so a leak shows.
-- House A's values have at most one decimal and stay below 24 °C and 80 %;
-- its rain sums are multiples of 6 mm. Readings
-- every UTC hour from 2026-08-31 22:00 (local midnight of 1 September in
-- Madrid, so that day is whole) to the last whole hour, so
-- questions can name September 2026 or say "yesterday". Values depend only on the day of the year and the
-- UTC hour, so the expected answers are computed from these tables.

TRUNCATE houses, weather_cells, readings, source_status_history, devices, weather_hourly CASCADE;
DELETE FROM sources WHERE key LIKE 'eval-%';

INSERT INTO weather_cells (latitude, longitude) VALUES (40.42, -3.70), (40.71, -74.01);
INSERT INTO houses (name, time_zone, latitude, longitude, weather_cell_id)
SELECT 'Casa de campo', 'Europe/Madrid', 40.416775, -3.703790, id FROM weather_cells WHERE latitude = 40.42;
INSERT INTO houses (name, time_zone, latitude, longitude, weather_cell_id)
SELECT 'Loft', 'America/New_York', 40.712800, -74.006000, id FROM weather_cells WHERE latitude = 40.71;

INSERT INTO locations (house_id, key, name, position, kind)
SELECT h.id, l.key, l.name, l.position, l.kind
FROM houses h
JOIN (VALUES ('Casa de campo', 'salon', 'Salón', 1, 'indoor'),
             ('Casa de campo', 'dormitorio-dos', 'Dormitorio dos', 2, 'indoor'),
             ('Casa de campo', 'jardin', 'Jardín', 3, 'outdoor'),
             ('Loft', 'den', 'Den', 1, 'indoor'),
             ('Loft', 'yard', 'Yard', 2, 'outdoor')) AS l (house, key, name, position, kind) ON l.house = h.name;

INSERT INTO sources (key, simulated)
SELECT 'eval-' || key, false FROM locations;

INSERT INTO devices (provider, device_id, source_id, name, profile, location_id)
SELECT 'test', l.key, s.id, d.name, 'th', l.id
FROM locations l
JOIN sources s ON s.key = 'eval-' || l.key
JOIN (VALUES ('salon', 'Sensor salón'), ('dormitorio-dos', 'Sensor dormitorio'), ('jardin', 'Sensor jardín'),
             ('den', 'Den sensor'), ('yard', 'Yard sensor')) AS d (key, name) ON d.key = l.key;

-- Readings: d is the day of the year, h the UTC hour.
INSERT INTO readings (location_id, source_id, measured_at, temperature_c, humidity_pct)
SELECT l.id, s.id, t,
       CASE l.key
           WHEN 'salon' THEN 20 + (d % 7) * 0.3 + (h % 12) * 0.1
           WHEN 'dormitorio-dos' THEN 18 + (d % 5) * 0.4 + (h % 6) * 0.2
           WHEN 'jardin' THEN 8 + (d % 9) * 0.8 + (h % 12) * 0.5
           WHEN 'den' THEN 30.7
           ELSE 31.3
       END,
       CASE l.key
           WHEN 'salon' THEN 45 + d % 6
           WHEN 'dormitorio-dos' THEN 55 + d % 4
           WHEN 'jardin' THEN 70 + h % 10
           WHEN 'den' THEN 90.7
           ELSE 95.3
       END
FROM locations l
JOIN sources s ON s.key = 'eval-' || l.key
CROSS JOIN generate_series(timestamptz '2026-08-31 22:00+00', date_trunc('hour', pinned_now()) - interval '1 hour', interval '1 hour') t
CROSS JOIN LATERAL (SELECT extract(doy FROM t AT TIME ZONE 'UTC')::int AS d, extract(hour FROM t AT TIME ZONE 'UTC')::int AS h) x;

-- No reading of the Jardín on 2026-09-18 (local): "outside" with no outdoor
-- sensor data gets the weather.
DELETE FROM readings r USING locations l
WHERE l.id = r.location_id AND l.key = 'jardin' AND (r.measured_at AT TIME ZONE 'Europe/Madrid')::date = '2026-09-18';

-- Battery and signal, constant per device, reported every day at 12:00 UTC.
INSERT INTO source_status_history (source_id, location_id, received_at, battery_pct, signal_dbm)
SELECT s.id, l.id, t,
       CASE l.key WHEN 'salon' THEN 87 WHEN 'dormitorio-dos' THEN 64 WHEN 'jardin' THEN 15 ELSE 99 END,
       CASE l.key WHEN 'salon' THEN -60 WHEN 'dormitorio-dos' THEN -71 WHEN 'jardin' THEN -82 ELSE -40 END
FROM locations l
JOIN sources s ON s.key = 'eval-' || l.key
CROSS JOIN generate_series(timestamptz '2026-09-01 12:00+00', pinned_now(), interval '1 day') t;

-- Weather of each house's cell, every UTC hour; rain from 10 to 13 UTC on
-- days whose day of the year is a multiple of 5.
INSERT INTO weather_hourly (cell_id, hour, provider, temperature_c, relative_humidity_pct,
    precipitation_mm, sunshine_duration_s, cloud_cover_pct, fetched_at)
SELECT c.id, t, 'test',
       CASE WHEN c.latitude = 40.42 THEN 12 + (d % 8) ELSE 25.3 END,
       CASE WHEN c.latitude = 40.42 THEN 60 ELSE 85.3 END,
       CASE WHEN c.latitude = 40.42 AND d % 5 = 0 AND h BETWEEN 10 AND 13 THEN 1.5 ELSE 0 END,
       CASE WHEN h BETWEEN 8 AND 17 THEN 1800 ELSE 0 END,
       50, pinned_now()
FROM weather_cells c
CROSS JOIN generate_series(timestamptz '2026-08-31 22:00+00', date_trunc('hour', pinned_now()) - interval '1 hour', interval '1 hour') t
CROSS JOIN LATERAL (SELECT extract(doy FROM t AT TIME ZONE 'UTC')::int AS d, extract(hour FROM t AT TIME ZONE 'UTC')::int AS h) x;

-- Helpers for the expected answers, in their own schema: readings and
-- weather in house A's local time, and house A's local date today.
DROP SCHEMA IF EXISTS eval CASCADE;
CREATE SCHEMA eval;
CREATE VIEW eval.readings AS
SELECT h.name AS house, l.name AS location, (r.measured_at AT TIME ZONE h.time_zone) AS local_ts,
       r.measured_at, r.temperature_c::float8 AS temperature, r.humidity_pct::float8 AS humidity
FROM readings r JOIN locations l ON l.id = r.location_id JOIN houses h ON h.id = l.house_id;
CREATE VIEW eval.weather AS
SELECT h.name AS house, (w.hour AT TIME ZONE h.time_zone) AS local_ts, w.temperature_c::float8 AS temperature,
       w.precipitation_mm::float8 AS precipitation
FROM weather_hourly w JOIN houses h ON h.weather_cell_id = w.cell_id;
CREATE FUNCTION eval.today() RETURNS date LANGUAGE sql STABLE AS $$ SELECT (pinned_now() AT TIME ZONE 'Europe/Madrid')::date $$;
