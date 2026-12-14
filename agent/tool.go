package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/semantic"
)

// House is the only house the agent answers about: every query is filtered
// by it, so no other house's data can reach the model.
const House = "Casa de campo"

// Source names the weather data's origin; answers that use it must say so.
const Source = "Open-Meteo"

// metric describes one metric the tool serves.
type metric struct {
	table  string   // readings, status, or weather
	column string   // SQL column
	unit   string   // display unit
	aggs   []string // allowed aggregations
}

var metrics = map[string]metric{
	"temperature":         {"readings", "temperature_c", "°C", []string{"avg", "min", "max", "latest"}},
	"humidity":            {"readings", "humidity_pct", "%", []string{"avg", "min", "max", "latest"}},
	"battery":             {"status", "battery_pct", "%", []string{"latest"}},
	"signal":              {"status", "signal_dbm", "dBm", []string{"latest"}},
	"weather_temperature": {"weather", "temperature_c", "°C", []string{"avg", "min", "max"}},
	"precipitation":       {"weather", "precipitation_mm", "mm", []string{"sum"}},
}

var grains = []string{"total", "hour", "day", "week", "month"}

// Call is the tool's input as the model writes it.
type Call struct {
	Metrics []struct {
		Metric      string `json:"metric"`
		Aggregation string `json:"aggregation"`
	} `json:"metrics"`
	Locations []string `json:"locations"`
	Kinds     []string `json:"kinds"`
	GroupBy   string   `json:"group_by"`
	FirstDay  string   `json:"first_day"`
	LastDay   string   `json:"last_day"`
	Grain     string   `json:"grain"`
	Threshold *float64 `json:"threshold"`
}

// Place is one location of the house.
type Place struct {
	Name, Kind string
	Devices    []string
}

// Tool runs query_metrics on the database the fixtures were loaded into.
type Tool struct {
	Conn     *pgx.Conn
	Places   []Place
	TimeZone *time.Location
	Lang     string
}

// LoadPlaces reads house A's locations and devices.
func LoadPlaces(ctx context.Context, conn *pgx.Conn) ([]Place, *time.Location, error) {
	var tz string
	if err := conn.QueryRow(ctx, "SELECT time_zone FROM houses WHERE name = $1", House).Scan(&tz); err != nil {
		return nil, nil, fmt.Errorf("house %q: %w", House, err)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, nil, err
	}
	rows, err := conn.Query(ctx, `
		SELECT l.name, l.kind, coalesce(array_agg(d.name ORDER BY d.name) FILTER (WHERE d.name IS NOT NULL), '{}')
		FROM locations l JOIN houses h ON h.id = l.house_id LEFT JOIN devices d ON d.location_id = l.id
		WHERE h.name = $1 GROUP BY l.id, l.name, l.kind, l.position ORDER BY l.position`, House)
	if err != nil {
		return nil, nil, err
	}
	places, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Place, error) {
		var p Place
		return p, r.Scan(&p.Name, &p.Kind, &p.Devices)
	})
	return places, loc, err
}

// errCall is a call the model can correct: its message goes back to it.
type errCall struct{ msg string }

func (e errCall) Error() string { return e.msg }

func callErr(format string, args ...any) error { return errCall{fmt.Sprintf(format, args...)} }

// Result is what the tool returns: the data block for the scorer and the
// text the model reads.
type Result struct {
	Block    chat.DataBlock
	ForModel string
}

// Run validates c and runs it. An error of type errCall is the model's to
// correct; any other is a failure.
func (t *Tool) Run(ctx context.Context, raw string) (Result, error) {
	var c Call
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return Result{}, callErr("arguments are not valid JSON: %v", err)
	}
	q, err := t.validate(c)
	if err != nil {
		return Result{}, err
	}
	rows, err := t.query(ctx, q)
	if err != nil {
		return Result{}, err
	}
	return t.result(q, rows), nil
}

// plan is a validated call.
type plan struct {
	metrics   []chat.MetricLabel
	table     string
	locations []string // named in the call; nil when filtered by kind or not at all
	kinds     []string // the call's kind filter
	scope     []Place  // the places the query covers
	groupBy   string
	start     time.Time // local midnight of the first day
	end       time.Time // local midnight after the last day
	grain     string
	threshold *float64
	latest    bool
}

func (t *Tool) validate(c Call) (plan, error) {
	var q plan
	if len(c.Metrics) == 0 {
		return q, callErr("metrics: give at least one {metric, aggregation}")
	}
	for _, m := range c.Metrics {
		d, ok := metrics[m.Metric]
		if !ok {
			return q, callErr("metric %q: one of %s", m.Metric, strings.Join(sortedKeys(metrics), ", "))
		}
		if !slices.Contains(d.aggs, m.Aggregation) {
			return q, callErr("metric %s: aggregation one of %s", m.Metric, strings.Join(d.aggs, ", "))
		}
		if q.table != "" && q.table != d.table {
			return q, callErr("metrics %s and %s come from different sources: make one call for each", q.metrics[0].Metric, m.Metric)
		}
		q.table = d.table
		q.latest = q.latest || m.Aggregation == "latest"
		q.metrics = append(q.metrics, chat.MetricLabel{Metric: m.Metric, Aggregation: m.Aggregation, Label: m.Metric + " " + m.Aggregation})
	}
	if q.latest && len(q.metrics) > 1 {
		return q, callErr("latest: one metric per call")
	}
	if q.table == "weather" && (len(c.Locations) > 0 || len(c.Kinds) > 0) {
		return q, callErr("weather metrics are for the whole house: no locations or kinds")
	}
	if len(c.Locations) > 0 && len(c.Kinds) > 0 {
		return q, callErr("give locations or kinds, not both")
	}
	if q.table != "weather" {
		q.scope = t.Places
		if len(c.Locations) > 0 {
			q.scope = nil
			for _, n := range c.Locations {
				i := slices.IndexFunc(t.Places, func(p Place) bool { return strings.EqualFold(p.Name, n) })
				if i < 0 {
					return q, callErr("location %q is not in this house; its locations are %s", n, strings.Join(t.names(), ", "))
				}
				if !slices.ContainsFunc(q.scope, func(p Place) bool { return p.Name == t.Places[i].Name }) {
					q.scope = append(q.scope, t.Places[i])
					q.locations = append(q.locations, t.Places[i].Name)
				}
			}
		}
		if len(c.Kinds) > 0 {
			q.scope = nil
			for _, k := range c.Kinds {
				if k != "indoor" && k != "outdoor" {
					return q, callErr("kind %q: indoor or outdoor", k)
				}
				q.kinds = append(q.kinds, k)
				for _, p := range t.Places {
					if p.Kind == k {
						q.scope = append(q.scope, p)
					}
				}
			}
			slices.Sort(q.kinds)
			q.kinds = slices.Compact(q.kinds)
		}
	}
	switch c.GroupBy {
	case "", "none":
	case "location", "location_kind":
		if q.table == "weather" {
			return q, callErr("weather metrics are not grouped by place")
		}
		if q.table == "status" {
			return q, callErr("battery and signal are grouped by device")
		}
	case "device":
		if q.table != "status" {
			return q, callErr("group_by device: only for battery and signal")
		}
	default:
		return q, callErr("group_by: none, location, location_kind, or device")
	}
	q.groupBy = c.GroupBy
	if q.groupBy == "none" {
		q.groupBy = ""
	}
	if q.table == "status" {
		q.groupBy = "device"
	}
	// Named locations keep their rows apart, as each is asked for.
	if q.latest && q.table == "readings" || q.groupBy == "" && len(q.locations) > 0 {
		q.groupBy = "location"
	}
	if c.Threshold != nil {
		if q.table != "readings" || q.latest {
			return q, callErr("threshold: only with temperature or humidity over a period")
		}
		q.threshold = c.Threshold
	}
	if q.latest {
		return q, nil
	}
	if c.FirstDay == "" || c.LastDay == "" {
		return q, callErr("first_day and last_day (YYYY-MM-DD, both included) are required")
	}
	first, err1 := time.ParseInLocation("2006-01-02", c.FirstDay, t.TimeZone)
	last, err2 := time.ParseInLocation("2006-01-02", c.LastDay, t.TimeZone)
	if err1 != nil || err2 != nil {
		return q, callErr("first_day and last_day: dates as YYYY-MM-DD")
	}
	if last.Before(first) {
		return q, callErr("last_day is before first_day")
	}
	q.start, q.end = first, last.AddDate(0, 0, 1)
	q.grain = c.Grain
	if q.grain == "" {
		q.grain = "total"
	}
	if !slices.Contains(grains, q.grain) {
		return q, callErr("grain: one of %s", strings.Join(grains, ", "))
	}
	if q.threshold != nil {
		q.grain = "hour"
	}
	return q, nil
}

func (t *Tool) names() []string {
	out := make([]string, len(t.Places))
	for i, p := range t.Places {
		out[i] = p.Name
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (q plan) key(m chat.MetricLabel) string { return m.Metric + "." + m.Aggregation }

// query runs the plan as SQL on the raw tables, always for house A only.
func (t *Tool) query(ctx context.Context, q plan) ([]semantic.Row, error) {
	scope := make([]string, len(q.scope))
	for i, p := range q.scope {
		scope[i] = p.Name
	}
	const local = "(%s AT TIME ZONE h.time_zone)"
	var sql string
	args := []any{House}
	switch {
	case q.table == "status":
		col := metrics[q.metrics[0].Metric].column
		sql = `SELECT DISTINCT ON (d.id) to_char(s.received_at AT TIME ZONE h.time_zone, 'YYYY-MM-DD"T"HH24:MI'), d.name, l.name, l.kind, s.` + col + `::float8
			FROM source_status_history s JOIN devices d ON d.source_id = s.source_id JOIN locations l ON l.id = d.location_id
			JOIN houses h ON h.id = l.house_id
			WHERE h.name = $1 AND l.name = ANY($2) AND s.` + col + ` IS NOT NULL ORDER BY d.id, s.received_at DESC`
		args = append(args, scope)
	case q.latest:
		col := metrics[q.metrics[0].Metric].column
		sql = `SELECT DISTINCT ON (l.id) to_char(` + fmt.Sprintf(local, "r.measured_at") + `, 'YYYY-MM-DD"T"HH24:MI'), '', l.name, l.kind, r.` + col + `::float8
			FROM readings r JOIN locations l ON l.id = r.location_id JOIN houses h ON h.id = l.house_id
			WHERE h.name = $1 AND l.name = ANY($2) AND r.` + col + ` IS NOT NULL ORDER BY l.id, r.measured_at DESC`
		args = append(args, scope)
	default:
		ts, from, join, where := "r.measured_at", "readings r JOIN locations l ON l.id = r.location_id JOIN houses h ON h.id = l.house_id", "", "AND l.name = ANY($4)"
		if q.table == "weather" {
			ts, from, where = "w.hour", "weather_hourly w JOIN houses h ON h.weather_cell_id = w.cell_id", ""
		}
		lt := fmt.Sprintf(local, ts)
		bucket := "$2::timestamp"
		if q.grain != "total" {
			bucket = "date_trunc('" + q.grain + "', " + lt + ")"
		}
		group := "'', ''"
		switch q.groupBy {
		case "location":
			group = "l.name, l.kind"
		case "location_kind":
			group = "'', l.kind"
		}
		var vals []string
		for _, m := range q.metrics {
			col := metrics[m.Metric].column
			if q.table == "weather" {
				col = "w." + col
			} else {
				col = "r." + col
			}
			vals = append(vals, m.Aggregation+"("+col+")::float8")
		}
		sql = `SELECT to_char(` + bucket + `, 'YYYY-MM-DD"T"HH24:MI') AS b, '' AS dev, ` + group + `, ` + strings.Join(vals, ", ") + `
			FROM ` + from + join + `
			WHERE h.name = $1 AND ` + lt + ` >= $2::timestamp AND ` + lt + ` < $3::timestamp ` + where + `
			GROUP BY 1, 2, 3, 4 ORDER BY 1, 3, 4`
		args = append(args, q.start.Format("2006-01-02 15:04"), q.end.Format("2006-01-02 15:04"))
		if q.table != "weather" {
			args = append(args, scope)
		}
	}
	rs, err := t.Conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	defer rs.Close()
	var out []semantic.Row
	for rs.Next() {
		var b, dev, loc, kind string
		vals := make([]*float64, len(q.metrics))
		dest := []any{&b, &dev, &loc, &kind}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := rs.Scan(dest...); err != nil {
			return nil, err
		}
		r := semantic.Row{Bucket: b, Group: map[string]string{}, Values: map[string]*float64{}}
		switch q.groupBy {
		case "device":
			r.Group["device"], r.Group["location"] = dev, loc
		case "location":
			r.Group["location"] = loc
		case "location_kind":
			r.Group["location_kind"] = kind
		}
		for i, m := range q.metrics {
			r.Values[q.key(m)] = vals[i]
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

// result builds the data block and the text the model reads: every value
// already written as the answer must write it.
func (t *Tool) result(q plan, rows []semantic.Row) Result {
	in := chat.Interpretation{Metrics: q.metrics, Locations: q.locations, Threshold: q.threshold}
	if q.groupBy != "" {
		in.GroupBy = []string{q.groupBy}
	}
	if q.table != "weather" {
		for _, p := range q.scope {
			if !slices.Contains(in.LocationKinds, p.Kind) {
				in.LocationKinds = append(in.LocationKinds, p.Kind)
			}
		}
		slices.Sort(in.LocationKinds)
		if len(q.kinds) > 0 {
			in.LocationKinds = q.kinds
		}
	}
	if !q.latest && q.table != "status" {
		in.Period = semantic.Interpreted{Period: "absolute", Start: q.start.Format("2006-01-02T15:04"), End: q.end.Format("2006-01-02T15:04"),
			TimeZone: t.TimeZone.String(), Grain: q.grain}
		in.PeriodText = periodText(t.Lang, q.start, q.end)
	}
	units := map[string]string{}
	for _, m := range q.metrics {
		units[q.key(m)] = metrics[m.Metric].unit
	}
	block := chat.DataBlock{Interpreted: in, Units: units, Rows: rows}

	var b strings.Builder
	if in.PeriodText != "" {
		fmt.Fprintf(&b, "period: %s\n", in.PeriodText)
	}
	if q.table == "weather" {
		fmt.Fprintf(&b, "source: %s (weather data for the house)\n", Source)
	}
	if len(rows) == 0 {
		b.WriteString("no data for this query\n")
	}
	above := map[string]int{}
	for _, r := range rows {
		var parts []string
		if g := groupLabel(r); g != "" {
			parts = append(parts, g)
		}
		if q.grain != "total" && !q.latest && q.table != "status" {
			parts = append(parts, bucketText(t.Lang, r.Bucket, q.grain))
		}
		if q.latest || q.table == "status" {
			parts = append(parts, "at "+bucketText(t.Lang, r.Bucket, "hour"))
		}
		for _, m := range q.metrics {
			v := r.Values[q.key(m)]
			if v == nil {
				parts = append(parts, q.key(m)+" no data")
				continue
			}
			parts = append(parts, q.key(m)+" "+chat.FormatValue(t.Lang, *v, units[q.key(m)]))
			if q.threshold != nil && *v > *q.threshold {
				above[groupLabel(r)]++
			}
		}
		b.WriteString(strings.Join(parts, " · ") + "\n")
	}
	if q.threshold != nil {
		hours := "hours"
		if t.Lang == chat.Spanish {
			hours = "horas"
		}
		groups := map[string]bool{}
		for _, r := range rows {
			groups[groupLabel(r)] = true
		}
		for _, g := range sortedKeys(groups) {
			fmt.Fprintf(&b, "above %g: %s %d %s\n", *q.threshold, g, above[g], hours)
		}
	}
	return Result{Block: block, ForModel: b.String()}
}

func groupLabel(r semantic.Row) string {
	for _, k := range []string{"device", "location", "location_kind"} {
		if v := r.Group[k]; v != "" {
			return v
		}
	}
	return ""
}

// periodText writes [start, end) the way the answer cites it. The scorer
// removes this text from the answer before reading its figures.
func periodText(lang string, start, end time.Time) string {
	last := end.AddDate(0, 0, -1)
	date := func(t time.Time) string {
		if lang == chat.Spanish {
			return t.Format("02/01/2006")
		}
		return t.Format("Jan 2, 2006")
	}
	switch {
	case !last.After(start) && lang == chat.Spanish:
		return "el " + date(start)
	case !last.After(start):
		return "on " + date(start)
	case lang == chat.Spanish:
		return "del " + date(start) + " al " + date(last)
	}
	return "from " + date(start) + " to " + date(last)
}

func bucketText(lang, bucket, grain string) string {
	t, err := time.Parse("2006-01-02T15:04", bucket)
	if err != nil {
		return bucket
	}
	d := t.Format("Jan 2, 2006")
	if lang == chat.Spanish {
		d = t.Format("02/01/2006")
	}
	switch grain {
	case "hour":
		return d + " " + t.Format("15:04")
	case "week":
		if lang == chat.Spanish {
			return "semana del " + d
		}
		return "week of " + d
	case "month":
		if lang == chat.Spanish {
			return monthsES[t.Month()-1] + " de " + t.Format("2006")
		}
		return t.Format("January 2006")
	}
	return d
}

var monthsES = []string{"enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"}

// isCallErr reports whether err is the model's to correct.
func isCallErr(err error) bool {
	var e errCall
	return errors.As(err, &e)
}

// MetricInfo describes a metric the tool serves, for the interpretation
// judge's catalog: its name, where it comes from, and its aggregations.
type MetricInfo struct {
	Name, Source, Unit string
	Aggregations       []string
}

// Metrics lists the metrics the tool serves, by name.
func Metrics() []MetricInfo {
	source := map[string]string{"readings": "the house's sensors", "status": "the devices' status", "weather": "the house's weather (" + Source + ")"}
	var out []MetricInfo
	for _, name := range sortedKeys(metrics) {
		m := metrics[name]
		out = append(out, MetricInfo{Name: name, Source: source[m.table], Unit: m.unit, Aggregations: m.aggs})
	}
	return out
}
