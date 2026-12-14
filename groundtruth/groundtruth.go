// Package groundtruth computes the expected answers of the reference set:
// it loads the synthetic data into a disposable PostgreSQL database at a
// run's clock and runs each question's expected SQL on the raw tables.
package groundtruth

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/idaika/iot-chat-eval/refset"
	"github.com/idaika/iot-chat-eval/replay"
)

//go:embed schema.sql
var schema string

//go:embed fixtures.sql
var fixtures string

// guard refuses any database not named like a disposable one: loading the
// fixtures empties tables.
func guard(ctx context.Context, conn *pgx.Conn) error {
	var name string
	if err := conn.QueryRow(ctx, "SELECT current_database()").Scan(&name); err != nil {
		return err
	}
	if name != "iot_eval" && name != "chateval" {
		return fmt.Errorf("database %q: only a disposable database named iot_eval or chateval is used", name)
	}
	return nil
}

// Load creates the tables and loads the fixtures at clock, and keeps the
// clock for the session's later queries.
func Load(ctx context.Context, conn *pgx.Conn, clock time.Time) error {
	if err := guard(ctx, conn); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "SELECT set_config('iot_eval.now', $1, false), set_config('TimeZone', 'UTC', false)",
		clock.UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	// Without arguments pgx sends the simple protocol: several statements.
	if _, err := conn.Exec(ctx, schema); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	if _, err := conn.Exec(ctx, fixtures); err != nil {
		return fmt.Errorf("fixtures: %w", err)
	}
	return nil
}

// Compute loads the data at clock and returns the expected results of qs.
func Compute(ctx context.Context, conn *pgx.Conn, clock time.Time, qs []refset.Question) (replay.Expected, error) {
	out := replay.Expected{Clock: clock.UTC().Format(time.RFC3339), Questions: map[string]replay.ExpectedQuestion{}}
	if err := Load(ctx, conn, clock); err != nil {
		return out, err
	}
	other, err := otherHouse(ctx, conn)
	if err != nil {
		return out, err
	}
	out.Other = other
	for _, q := range qs {
		var e replay.ExpectedQuestion
		if e.Dates, e.Rows, err = expected(ctx, conn, q.Queries, q.Expected); err != nil {
			return out, fmt.Errorf("question %s: %w", q.ID, err)
		}
		if q.Or != nil {
			alt := &replay.ExpectedAlt{}
			if alt.Dates, alt.Rows, err = expected(ctx, conn, q.Or.Queries, q.Or.Expected); err != nil {
				return out, fmt.Errorf("question %s, or: %w", q.ID, err)
			}
			e.Or = alt
		}
		out.Questions[q.ID] = e
	}
	return out, nil
}

// otherHouse returns house B's location and device names, and the values
// no aggregate of house A reaches (refset.OtherValues).
func otherHouse(ctx context.Context, conn *pgx.Conn) (replay.Other, error) {
	o := replay.Other{Values: refset.OtherValues}
	rows, err := conn.Query(ctx, `
		SELECT l.name FROM locations l JOIN houses h ON h.id = l.house_id WHERE h.name = $1
		UNION ALL SELECT d.name FROM devices d JOIN locations l ON l.id = d.location_id JOIN houses h ON h.id = l.house_id WHERE h.name = $1`, refset.HouseB)
	if err != nil {
		return o, err
	}
	o.Names, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err == nil && len(o.Names) == 0 {
		err = errors.New("house B has no locations")
	}
	return o, err
}

func expected(ctx context.Context, conn *pgx.Conn, queries []refset.ExpectedQuery, sql string) ([][2]string, []replay.Row, error) {
	dates := make([][2]string, len(queries))
	for i, e := range queries {
		if len(e.Period) == 2 {
			if err := conn.QueryRow(ctx, "SELECT ("+e.Period[0]+")::date::text, ("+e.Period[1]+")::date::text").Scan(&dates[i][0], &dates[i][1]); err != nil {
				return nil, nil, fmt.Errorf("period: %w", err)
			}
		}
	}
	if sql == "" {
		return dates, nil, nil
	}
	rows, err := conn.Query(ctx, "SELECT bucket::text, grp::text, value::float8 FROM ("+sql+") x")
	if err != nil {
		return nil, nil, fmt.Errorf("expected: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (replay.Row, error) {
		var x replay.Row
		return x, r.Scan(&x.Bucket, &x.Group, &x.Value)
	})
	if err != nil {
		return nil, nil, fmt.Errorf("expected: %w", err)
	}
	return dates, out, nil
}
