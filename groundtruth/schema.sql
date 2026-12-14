-- The tables fixtures.sql fills: a subset of IoT_B's schema, with only the
-- columns the fixtures and the expected answers use. Column types match the
-- application's, because averages depend on them.

CREATE TABLE IF NOT EXISTS weather_cells (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    latitude  numeric(4, 2) NOT NULL,
    longitude numeric(5, 2) NOT NULL,
    UNIQUE (latitude, longitude)
);

CREATE TABLE IF NOT EXISTS houses (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name            text NOT NULL,
    time_zone       text NOT NULL,
    latitude        numeric(8, 6),
    longitude       numeric(9, 6),
    weather_cell_id bigint REFERENCES weather_cells (id)
);

CREATE TABLE IF NOT EXISTS locations (
    id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    house_id bigint NOT NULL REFERENCES houses (id),
    key      text   NOT NULL,
    name     text   NOT NULL,
    position int    NOT NULL,
    kind     text   NOT NULL CHECK (kind IN ('indoor', 'outdoor')),
    UNIQUE (house_id, key)
);

CREATE TABLE IF NOT EXISTS sources (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    key       text    NOT NULL UNIQUE,
    simulated boolean NOT NULL
);

CREATE TABLE IF NOT EXISTS devices (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    provider    text   NOT NULL,
    device_id   text   NOT NULL,
    source_id   bigint NOT NULL UNIQUE REFERENCES sources (id),
    name        text   NOT NULL,
    profile     text,
    location_id bigint REFERENCES locations (id),
    UNIQUE (provider, device_id)
);

CREATE TABLE IF NOT EXISTS readings (
    location_id   bigint           NOT NULL REFERENCES locations (id),
    source_id     bigint           NOT NULL REFERENCES sources (id),
    measured_at   timestamptz      NOT NULL,
    temperature_c double precision,
    humidity_pct  double precision,
    PRIMARY KEY (location_id, measured_at, source_id)
);

CREATE TABLE IF NOT EXISTS source_status_history (
    source_id   bigint      NOT NULL REFERENCES sources (id),
    location_id bigint      REFERENCES locations (id),
    received_at timestamptz NOT NULL,
    battery_pct smallint,
    signal_dbm  smallint,
    PRIMARY KEY (source_id, received_at)
);

CREATE TABLE IF NOT EXISTS weather_hourly (
    cell_id               bigint      NOT NULL REFERENCES weather_cells (id),
    hour                  timestamptz NOT NULL,
    provider              text        NOT NULL,
    temperature_c         real,
    relative_humidity_pct real,
    precipitation_mm      real,
    sunshine_duration_s   real,
    cloud_cover_pct       real,
    fetched_at            timestamptz NOT NULL,
    PRIMARY KEY (cell_id, hour)
);

-- The clock of a recorded run: every now() of the fixtures and of the
-- expected answers reads it, set per session with set_config('iot_eval.now', ...).
CREATE OR REPLACE FUNCTION pinned_now() RETURNS timestamptz LANGUAGE sql STABLE
AS $$ SELECT current_setting('iot_eval.now')::timestamptz $$;
