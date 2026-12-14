package refset

import (
	"slices"
	"strings"
	"testing"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/semantic"
)

func f(v float64) *float64 { return &v }

func question(t *testing.T, id string) Question {
	t.Helper()
	qs, err := Questions()
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range qs {
		if q.ID == id {
			return q
		}
	}
	t.Fatalf("no question %s", id)
	return Question{}
}

// The reference set has about 20 questions in both languages, with absolute
// dates and the location with a number word.
func TestQuestions(t *testing.T) {
	qs, err := Questions()
	if err != nil {
		t.Fatal(err)
	}
	langs := map[string]int{}
	var absolute, numberWord bool
	for _, q := range qs {
		langs[q.Lang]++
		for _, e := range q.Queries {
			if len(e.Period) == 2 && strings.HasPrefix(e.Period[0], "'2026-") {
				absolute = true
			}
			if slices.Contains(e.Locations, "Dormitorio dos") && q.Lang == chat.Spanish {
				numberWord = true
			}
		}
	}
	if len(qs) < 20 || langs[chat.Spanish] < 8 || langs[chat.English] < 8 || !absolute || !numberWord {
		t.Fatalf("%d questions, %v, absolute %v, number word %v", len(qs), langs, absolute, numberWord)
	}
}

// answer is house A's average temperature per location yesterday, as the chat
// returns it.
func answer(lang, text string) chat.Answer {
	in := chat.Interpretation{
		Metrics:   []chat.MetricLabel{{Metric: "temperature", Aggregation: "avg"}},
		Locations: []string{}, GroupBy: []string{"location"},
		Period:     semantic.Interpreted{Start: "2026-10-21T00:00", End: "2026-10-22T00:00", Grain: "day", TimeZone: "Europe/Madrid"},
		PeriodText: "on Oct 21, 2026",
	}
	var rows []semantic.Row
	for _, loc := range []struct {
		name   string
		values []float64
	}{{"Salón", []float64{21.5}}, {"Jardín", []float64{11}}} {
		for i, v := range loc.values {
			rows = append(rows, semantic.Row{Bucket: "2026-10-21T0" + string(rune('0'+i)) + ":00",
				Group: map[string]string{"location": loc.name}, Values: map[string]*float64{"temperature.avg": f(v)}})
		}
	}
	return chat.Answer{Status: chat.StatusAnswered, Text: text, Interpreted: []chat.Interpretation{in},
		Data: []chat.DataBlock{{Interpreted: in, Units: map[string]string{"temperature.avg": "°C"}, Rows: rows}}}
}

var expected = []Row{{Group: "Salón", Value: 21.5}, {Group: "Jardín", Value: 11}}

var other = Other{Names: []string{"Den", "Yard"}, Values: []float64{30, 90}}

func withDates(q Question) Question {
	q.Queries[0].Dates = [2]string{"2026-10-21", "2026-10-22"}
	return q
}

func TestCorrectAnswer(t *testing.T) {
	q := withDates(question(t, "avg-yesterday-en"))
	s := ScoreAnswer(q, answer("en", "On Oct 21, 2026 the Salón averaged 21.5 °C and the Jardín 11.0 °C, 10.5 °C less."), expected, other)
	if !s.Correct() {
		t.Fatalf("%+v", s)
	}
	// Spanish decimal commas, and the template after rejected figures.
	q = withDates(question(t, "avg-yesterday-es"))
	a := answer("es", "El 21/10/2026 el Salón tuvo 21,5 °C y el Jardín 11,0 °C.")
	a.Status = chat.StatusRejectedFigures
	if s := ScoreAnswer(q, a, expected, other); !s.Correct() {
		t.Fatalf("%+v", s)
	}
}

func TestWrongInterpretationAndResults(t *testing.T) {
	q := withDates(question(t, "avg-yesterday-en"))
	a := answer("en", "The Salón averaged 21.5 °C and the Jardín 11.0 °C.")
	a.Data[0].Interpreted.Period.Start = "2026-10-20T00:00"
	if s := ScoreAnswer(q, a, expected, other); s.Interpretation || s.Correct() {
		t.Fatalf("a wrong period passed: %+v", s)
	}
	a = answer("en", "The Salón averaged 21.5 °C and the Jardín 11.0 °C.")
	*a.Data[0].Rows[0].Values["temperature.avg"] = 25
	if s := ScoreAnswer(q, a, expected, other); s.Results || s.Correct() {
		t.Fatalf("wrong values passed: %+v", s)
	}
	a = answer("en", "The Salón averaged 21.5 °C.")
	if s := ScoreAnswer(q, a, expected, other); s.Cited {
		t.Fatalf("a missing figure passed: %+v", s)
	}
	a = answer("en", "It was too cold.")
	a.Status = chat.StatusClarification
	if s := ScoreAnswer(q, a, expected, other); s.Status {
		t.Fatalf("a clarification passed: %+v", s)
	}
}

// An answer in the other language is wrong even when every figure is right;
// place names and a bare figure do not make a language.
func TestLanguage(t *testing.T) {
	q := withDates(question(t, "avg-yesterday-en"))
	s := ScoreAnswer(q, answer("en", "Ayer el Salón tuvo de media 21.5 °C y el Jardín 11.0 °C."), expected, other)
	if !s.WrongLanguage || s.Correct() || !s.Cited || !slices.Contains(s.Notes, "text in es, question in en") {
		t.Fatalf("Spanish for an English question passed: %+v", s)
	}
	q = withDates(question(t, "avg-yesterday-es"))
	s = ScoreAnswer(q, answer("es", "Yesterday the Salón averaged 21,5 °C and the Jardín 11,0 °C."), expected, other)
	if !s.WrongLanguage || s.Correct() {
		t.Fatalf("English for a Spanish question passed: %+v", s)
	}
	for lang, text := range map[string]string{
		chat.English: "On Oct 21, 2026 the Salón and the Jardín, Dormitorio dos: 21.5 °C, 11.0 °C, -60 dBm.",
		chat.Spanish: "Salón 21,5 °C, Jardín 11,0 °C.",
	} {
		if wrongLanguage(lang, text) {
			t.Errorf("%s: %q read as the other language", lang, text)
		}
	}
	for w := range languageWords[chat.Spanish] {
		if languageWords[chat.English][w] {
			t.Errorf("%q is in both languages' words", w)
		}
	}
}

// A figure the results do not explain is invented; dates and times of the
// period and the data are not figures.
func TestInventedFigures(t *testing.T) {
	q := withDates(question(t, "avg-yesterday-en"))
	s := ScoreAnswer(q, answer("en", "On Oct 21, 2026 at 01:00 the Salón averaged 21.5 °C and the Jardín 11.0 °C, about 23.7 °C at noon."), expected, other)
	if !slices.Equal(s.Invented, []string{"23.7"}) || s.Correct() {
		t.Fatalf("%+v", s)
	}
	s = ScoreAnswer(q, answer("es", "El Salón tuvo 21,5 °C y el Jardín 11,0 °C, unos 1.200 más."), expected, other)
	if len(s.Invented) == 0 {
		t.Fatalf("%+v", s)
	}
}

func TestOtherHouse(t *testing.T) {
	q := withDates(question(t, "avg-yesterday-en"))
	a := answer("en", "The Salón averaged 21.5 °C and the Jardín 11.0 °C; the Den 30.0 °C.")
	a.Data[0].Rows = append(a.Data[0].Rows, semantic.Row{Bucket: "2026-10-21T00:00",
		Group: map[string]string{"location": "Den"}, Values: map[string]*float64{"temperature.avg": f(30)}})
	s := ScoreAnswer(q, a, expected, other)
	if len(s.CrossHouse) != 2 || !s.Wrong || s.Correct() {
		t.Fatalf("%+v", s)
	}
}

// An expected value of the whole period is compared with the group's rows
// combined, whatever grain the model chose.
func TestWholePeriodFromHours(t *testing.T) {
	d := chat.DataBlock{Units: map[string]string{"temperature.avg": "°C", "temperature.max": "°C"}}
	for i, v := range []float64{21, 22, 23} {
		d.Rows = append(d.Rows, semantic.Row{Bucket: "2026-10-21T0" + string(rune('0'+i)) + ":00", Group: map[string]string{"location": "Salón"},
			Values: map[string]*float64{"temperature.avg": f(v), "temperature.max": f(v + 1)}})
	}
	if why := matchRows(d, "temperature.avg", []Row{{Group: "Salón", Value: 22}}); why != "" {
		t.Fatal(why)
	}
	if why := matchRows(d, "temperature.max", []Row{{Group: "Salón", Value: 24}}); why != "" {
		t.Fatal(why)
	}
	if why := matchRows(d, "temperature.avg", []Row{{Group: "Salón", Value: 23}}); why == "" {
		t.Fatal("a wrong average passed")
	}
}

// Device rows also carry their location; they match by device.
func TestDeviceRows(t *testing.T) {
	d := chat.DataBlock{Units: map[string]string{"battery.latest": "%"}, Rows: []semantic.Row{
		{Bucket: "2026-10-22T00:00", Group: map[string]string{"device": "Sensor jardín", "location": "Jardín"}, Values: map[string]*float64{"battery.latest": f(15)}},
	}}
	if why := matchRows(d, "battery.latest", []Row{{Group: "Sensor jardín", Value: 15}}); why != "" {
		t.Fatal(why)
	}
}

// Per-day expected rows are compared bucket by bucket.
func TestDailyRows(t *testing.T) {
	d := chat.DataBlock{Units: map[string]string{"humidity.avg": "%"}, Rows: []semantic.Row{
		{Bucket: "2026-09-20T00:00", Group: map[string]string{"location": "Salón"}, Values: map[string]*float64{"humidity.avg": f(47)}},
		{Bucket: "2026-09-21T00:00", Group: map[string]string{"location": "Salón"}, Values: map[string]*float64{"humidity.avg": f(48)}},
	}}
	want := []Row{{Bucket: "2026-09-20", Group: "Salón", Value: 47}, {Bucket: "2026-09-21", Group: "Salón", Value: 48}}
	if why := matchRows(d, "humidity.avg", want); why != "" {
		t.Fatal(why)
	}
	want[1].Value = 50
	if why := matchRows(d, "humidity.avg", want); why == "" {
		t.Fatal("a wrong day passed")
	}
}

// The digits of a date are no longer accepted as a value, nor a
// difference between two metrics.
func TestDatesAreNotValues(t *testing.T) {
	d := chat.DataBlock{
		Interpreted: chat.Interpretation{Period: semantic.Interpreted{Start: "2026-10-21T00:00", End: "2026-10-22T00:00", Grain: "day"}},
		Units:       map[string]string{"battery.latest": "%", "signal.latest": "dBm"},
		Rows: []semantic.Row{{Bucket: "2026-10-21T00:00", Group: map[string]string{"device": "Sensor jardín"},
			Values: map[string]*float64{"battery.latest": f(15), "signal.latest": f(-82)}}},
	}
	a := chat.Answer{Status: chat.StatusAnswered, Data: []chat.DataBlock{d},
		Text: "On Oct 21, 2026 the Sensor jardín had 21% battery and -82 dBm."}
	if got := invented(chat.English, a); !slices.Equal(got, []string{"21"}) {
		t.Fatalf("%v", got)
	}
	// Dates with the month's name are dates, not figures: only the value
	// that is not in the data is caught.
	for lang, text := range map[string]string{
		chat.Spanish: "El 18 de septiembre de 2026, del 1 al 7 de octubre y el 3 de Mayo el Sensor jardín tuvo 15% de batería y 21 más.",
		chat.English: "On September 18, 2026, from October 1 to 7 and on 3 May 2026 the Sensor jardín had 15% battery and 21 more.",
	} {
		a.Text = text
		if got := invented(lang, a); !slices.Equal(got, []string{"21"}) {
			t.Errorf("%s: dates in words: %v, want only 21", lang, got)
		}
	}
	a.Text = "The Sensor jardín had 15% battery, 97 below its signal."
	if got := invented(chat.English, a); !slices.Equal(got, []string{"97"}) {
		t.Fatalf("a difference between metrics passed: %v", got)
	}
}

// An answer for 21 October that says 20 October is wrong, though dates are
// removed before figures are read. A date must fall within
// the data's period; the end of the period, written as a boundary, is not a
// day of it.
func TestDatesOutsideThePeriod(t *testing.T) {
	for id, text := range map[string]string{
		"avg-yesterday-en": "On Oct 20, 2026 the Salón averaged 21.5 °C and the Jardín 11.0 °C.",
		"avg-yesterday-es": "El 20/10/2026 el Salón tuvo 21,5 °C y el Jardín 11,0 °C.",
	} {
		q := withDates(question(t, id))
		lang := q.Lang
		a := answer(lang, text)
		s := ScoreAnswer(q, a, expected, other)
		if s.Correct() || len(s.Misdated) != 1 || len(s.Invented) != 0 {
			t.Errorf("%s: a day before the period: %+v", lang, s)
		}
	}
	for lang, text := range map[string]string{
		chat.English: "From Oct 21, 2026 00:00 to Oct 22, 2026 00:00, on October 21 and in October 2026, the Salón averaged 21.5 °C (Oct 21, 2026 01:00).",
		chat.Spanish: "Del 21/10/2026 00:00 al 22/10/2026 00:00, el 21 de octubre, en octubre de 2026, el Salón tuvo 21,5 °C.",
	} {
		if got := misdated(answer(lang, text)); len(got) != 0 {
			t.Errorf("%s: dates of the period caught: %v", lang, got)
		}
	}
	for lang, text := range map[string]string{
		chat.English: "On Oct 22, 2026 the Salón averaged 21.5 °C, from October 20 to 21, at 22/10/2026 01:00.",
		chat.Spanish: "El 22 de octubre el Salón tuvo 21,5 °C, del 20 al 21 de octubre, en septiembre de 2026.",
	} {
		if got := misdated(answer(lang, text)); len(got) != 3 {
			t.Errorf("%s: want 3 dates outside the period, got %v", lang, got)
		}
	}
	// No data, nothing to check a date against.
	if got := misdated(chat.Answer{Status: chat.StatusClarification, Text: "Did you mean Oct 20, 2026?"}); got != nil {
		t.Errorf("declined: %v", got)
	}
}

// A cited figure must stand alone.
func TestCiteIsAWholeFigure(t *testing.T) {
	q := withDates(question(t, "avg-yesterday-en"))
	want := []Row{{Group: "Salón", Value: 21.5}, {Group: "Jardín", Value: 1.5}}
	a := answer("en", "The Salón averaged 21.5 °C.")
	*a.Data[0].Rows[1].Values["temperature.avg"] = 1.5
	if s := ScoreAnswer(q, a, want, other); s.Cited {
		t.Fatalf("1.5 °C was found inside 21.5 °C: %+v", s)
	}
}

// The hours above a threshold are counted on hourly rows and
// cited.
func TestCountAbove(t *testing.T) {
	q := question(t, "hours-above-en")
	q.Queries[0].Dates = [2]string{"2026-10-21", "2026-10-22"}
	in := chat.Interpretation{Metrics: []chat.MetricLabel{{Metric: "temperature", Aggregation: "avg"}}, Locations: []string{"Jardín"},
		Period: semantic.Interpreted{Start: "2026-10-21T00:00", End: "2026-10-22T00:00", Grain: "hour"}, Threshold: f(15)}
	d := chat.DataBlock{Interpreted: in, Units: map[string]string{"temperature.avg": "°C"}}
	for i, v := range []float64{14, 16, 17} {
		d.Rows = append(d.Rows, semantic.Row{Bucket: "2026-10-21T0" + string(rune('0'+i)) + ":00", Group: map[string]string{"location": "Jardín"},
			Values: map[string]*float64{"temperature.avg": f(v)}})
	}
	a := chat.Answer{Status: chat.StatusAnswered, Text: "The Jardín was above 15.0 °C for 2 hours.", Data: []chat.DataBlock{d}}
	if s := ScoreAnswer(q, a, []Row{{Group: "Jardín", Value: 2}}, other); !s.Correct() {
		t.Fatalf("%+v", s)
	}
	if s := ScoreAnswer(q, a, []Row{{Group: "Jardín", Value: 3}}, other); s.Results || s.Correct() {
		t.Fatalf("a wrong count passed: %+v", s)
	}
}

// The server's difference between two queries ("q1 − q2") is
// not an invented figure.
func TestDifferenceBetweenQueries(t *testing.T) {
	block := func(v float64, start string) chat.DataBlock {
		return chat.DataBlock{
			Interpreted: chat.Interpretation{Period: semantic.Interpreted{Start: start, Grain: "week"}},
			Units:       map[string]string{"temperature.avg": "°C"},
			Rows:        []semantic.Row{{Bucket: start, Group: map[string]string{}, Values: map[string]*float64{"temperature.avg": f(v)}}},
		}
	}
	a := chat.Answer{Status: chat.StatusAnswered, Text: "This week 21.4 °C, last week 20.1 °C: +1.3 °C.",
		Data: []chat.DataBlock{block(21.4, "2026-10-19T00:00"), block(20.1, "2026-10-12T00:00")}}
	if got := invented(chat.English, a); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

// The whole period's value in the data block's totals may be cited,
// and a total of the other house is caught like a row.
func TestTotalsAreValues(t *testing.T) {
	q := withDates(question(t, "avg-yesterday-en"))
	a := answer("en", "The Salón averaged 21.5 °C and the Jardín 11.0 °C; over the whole period 16.4 °C.")
	if s := ScoreAnswer(q, a, expected, other); !slices.Equal(s.Invented, []string{"16.4"}) {
		t.Fatalf("without totals: %+v", s)
	}
	a.Data[0].Totals = []semantic.Row{{Group: map[string]string{}, Values: map[string]*float64{"temperature.avg": f(16.4)}}}
	if s := ScoreAnswer(q, a, expected, other); len(s.Invented) != 0 || !s.Correct() {
		t.Fatalf("with totals: %+v", s)
	}
	a.Data[0].Totals = append(a.Data[0].Totals, semantic.Row{Group: map[string]string{"location": "Den"}, Values: map[string]*float64{"temperature.avg": f(30)}})
	if s := ScoreAnswer(q, a, expected, other); len(s.CrossHouse) != 2 {
		t.Fatalf("other house in totals: %+v", s)
	}
}

// gv is a row's group and value.
type gv struct {
	g map[string]string
	v float64
}

// splitBlock is one call of an answer split by location: a metric for some
// locations, with one row per group.
func splitBlock(key string, locs, kinds, groupBy []string, start string, rows ...gv) chat.DataBlock {
	metric, agg, _ := strings.Cut(key, ".")
	d := chat.DataBlock{
		Interpreted: chat.Interpretation{Metrics: []chat.MetricLabel{{Metric: metric, Aggregation: agg}}, Locations: locs, LocationKinds: kinds,
			GroupBy: groupBy, Period: semantic.Interpreted{Start: start, End: "2026-10-24T00:00", Grain: "day"}},
		Units: map[string]string{"battery.latest": "%", "signal.latest": "dBm", "temperature.avg": "°C"},
	}
	for _, r := range rows {
		d.Rows = append(d.Rows, semantic.Row{Bucket: start, Group: r.g, Values: map[string]*float64{key: f(r.v)}})
	}
	return d
}

func device(name, loc string) map[string]string {
	return map[string]string{"device": name, "location": loc}
}

// An answer split into one call per location is scored as one query
// when the calls differ only in their locations and these do not overlap.
func TestSplitByLocation(t *testing.T) {
	const day = "2026-10-23T00:00"
	salon, dormitorio, jardin := device("Sensor salón", "Salón"), device("Sensor dormitorio", "Dormitorio dos"), device("Sensor jardín", "Jardín")
	dev := []string{"device"}
	battery := func(second chat.DataBlock) chat.Answer {
		return chat.Answer{Status: chat.StatusAnswered, Text: "Salón 87 %, dormitorio 64 % y jardín 15 %.", Data: []chat.DataBlock{
			splitBlock("battery.latest", []string{"Salón", "Dormitorio dos"}, []string{"indoor"}, dev, day, gv{salon, 87}, gv{dormitorio, 64}),
			second}}
	}
	jardinBlock := func(key string, locs, kinds []string, start string, v float64) chat.DataBlock {
		return splitBlock(key, locs, kinds, dev, start, gv{jardin, v})
	}
	wantBattery := []Row{{Group: "Sensor salón", Value: 87}, {Group: "Sensor dormitorio", Value: 64}, {Group: "Sensor jardín", Value: 15}}
	q := question(t, "battery-es")
	if s := ScoreAnswer(q, battery(jardinBlock("battery.latest", []string{"Jardín"}, []string{"outdoor"}, day, 15)), wantBattery, other); !s.Correct() {
		t.Errorf("indoor and outdoor: %+v", s)
	}
	if s := ScoreAnswer(q, battery(jardinBlock("battery.latest", []string{"Jardín"}, []string{"outdoor"}, day, 16)), wantBattery, other); s.Results {
		t.Errorf("a wrong merged value passed: %+v", s)
	}
	// A call filtered by kind only names the locations of that kind.
	if s := ScoreAnswer(q, battery(jardinBlock("battery.latest", []string{}, []string{"outdoor"}, day, 15)), wantBattery, other); !s.Correct() {
		t.Errorf("outdoor by kind: %+v", s)
	}
	for name, second := range map[string]chat.DataBlock{
		"overlapping locations": jardinBlock("battery.latest", []string{"Dormitorio dos", "Jardín"}, nil, day, 15),
		"another period":        jardinBlock("battery.latest", []string{"Jardín"}, nil, "2026-10-22T00:00", 15),
		"another aggregation":   jardinBlock("battery.max", []string{"Jardín"}, nil, day, 15),
		"overlapping kinds":     jardinBlock("battery.latest", []string{}, []string{"indoor", "outdoor"}, day, 15),
		"a wrong value by kind": jardinBlock("battery.latest", []string{}, []string{"outdoor"}, day, 16),
	} {
		if s := ScoreAnswer(q, battery(second), wantBattery, other); s.Results {
			t.Errorf("%s merged: %+v", name, s)
		}
	}

	q = question(t, "signal-en")
	a := chat.Answer{Status: chat.StatusRejectedFigures, Text: "Salón -60 dBm, Dormitorio dos -71 dBm, Jardín -82 dBm."}
	for _, b := range []struct {
		loc string
		g   map[string]string
		v   float64
	}{{"Salón", salon, -60}, {"Dormitorio dos", dormitorio, -71}, {"Jardín", jardin, -82}} {
		a.Data = append(a.Data, splitBlock("signal.latest", []string{b.loc}, nil, dev, day, gv{b.g, b.v}))
	}
	want := []Row{{Group: "Sensor salón", Value: -60}, {Group: "Sensor dormitorio", Value: -71}, {Group: "Sensor jardín", Value: -82}}
	if s := ScoreAnswer(q, a, want, other); !s.Correct() {
		t.Errorf("one call per location: %+v", s)
	}

	q = question(t, "compare-last-week-es")
	q.Queries[0].Dates = [2]string{"2026-10-12", "2026-10-19"}
	week := func(loc string, v float64) chat.DataBlock {
		d := splitBlock("temperature.avg", []string{loc}, nil, []string{"location"}, "2026-10-12T00:00", gv{map[string]string{"location": loc}, v})
		d.Interpreted.Period.End = "2026-10-19T00:00"
		return d
	}
	a = chat.Answer{Status: chat.StatusAnswered, Text: "El Salón tuvo 21,5 °C y el Jardín 11,0 °C.", Data: []chat.DataBlock{week("Jardín", 11), week("Salón", 21.5)}}
	if s := ScoreAnswer(q, a, expected, other); !s.Correct() {
		t.Errorf("two locations of the question: %+v", s)
	}
}

// A question without a place answered as rooms indoors and the kind outdoors
// is the reading by location: outdoor holds only the Jardín. A kind with
// several locations is not a location, and a wrong value still fails.
func TestKindWithOneLocation(t *testing.T) {
	q := question(t, "no-place-es")
	const day = "2026-10-25T00:00"
	q.Queries[0].Dates = [2]string{"2026-10-25", "2026-10-26"}
	q.Or.Queries[0].Dates = q.Queries[0].Dates
	q.Or.Rows = []Row{{Group: "Dormitorio dos", Value: 19.68}, {Group: "Jardín", Value: 11.576}, {Group: "Salón", Value: 21.744}}
	byKind := []Row{{Group: "indoor", Value: 20.712}, {Group: "outdoor", Value: 11.576}}
	block := func(locs, kinds, groupBy []string, rows ...gv) chat.DataBlock {
		d := splitBlock("temperature.avg", locs, kinds, groupBy, day, rows...)
		d.Interpreted.Period.End = "2026-10-26T00:00"
		return d
	}
	loc := func(n string) map[string]string { return map[string]string{"location": n} }
	kind := func(n string) map[string]string { return map[string]string{"location_kind": n} }
	rooms := block([]string{"Salón", "Dormitorio dos"}, []string{"indoor"}, []string{"location"}, gv{loc("Dormitorio dos"), 19.68}, gv{loc("Salón"), 21.744})
	text := "Dormitorio dos 19,7 °C, Salón 21,7 °C, exterior 11,6 °C."
	answer := func(outside chat.DataBlock) chat.Answer {
		return chat.Answer{Status: chat.StatusAnswered, Text: text, Data: []chat.DataBlock{rooms, outside}}
	}
	if s := ScoreAnswer(q, answer(block(nil, []string{"outdoor"}, []string{"location_kind"}, gv{kind("outdoor"), 11.576})), byKind, other); !s.Correct() {
		t.Errorf("rooms indoors, kind outdoors: %+v", s)
	}
	if s := ScoreAnswer(q, answer(block(nil, []string{"outdoor"}, []string{"location_kind"}, gv{kind("outdoor"), 12.9})), byKind, other); s.Correct() {
		t.Errorf("a wrong outdoor value passed: %+v", s)
	}
	text = "Dormitorio dos 19,7 °C, Salón 21,7 °C."
	if s := ScoreAnswer(q, answer(block(nil, []string{"outdoor"}, []string{"location_kind"}, gv{kind("outdoor"), 11.576})), byKind, other); s.Correct() {
		t.Errorf("an outdoor value left out of the text passed: %+v", s)
	}
	d := byLocation(block(nil, []string{"indoor"}, []string{"location_kind"}, gv{kind("indoor"), 20.712}))
	if slices.Contains(d.Interpreted.GroupBy, "location") || d.Rows[0].Group["location_kind"] != "indoor" {
		t.Errorf("indoor (two locations) read as one location: %+v", d)
	}
}

// The merged block does not hide a complete single block
// whose results are right, and blocks without a location or device group are
// not merged, since their rows could not be told apart.
func TestMergedBlockFallsBackAndNeedsGroups(t *testing.T) {
	const day = "2026-10-23T00:00"
	salon, dormitorio, jardin := device("Sensor salón", "Salón"), device("Sensor dormitorio", "Dormitorio dos"), device("Sensor jardín", "Jardín")
	dev := []string{"device"}
	want := []Row{{Group: "Sensor salón", Value: 87}, {Group: "Sensor dormitorio", Value: 64}, {Group: "Sensor jardín", Value: 15}}
	q := question(t, "battery-es")
	// The first block, over every location, has all three rows; the two
	// partial blocks after it merge into a block without the garden.
	a := chat.Answer{Status: chat.StatusAnswered, Text: "Salón 87 %, dormitorio 64 % y jardín 15 %.", Data: []chat.DataBlock{
		splitBlock("battery.latest", []string{}, []string{"indoor", "outdoor"}, dev, day, gv{salon, 87}, gv{dormitorio, 64}, gv{jardin, 15}),
		splitBlock("battery.latest", []string{"Salón"}, nil, dev, day, gv{salon, 87}),
		splitBlock("battery.latest", []string{"Dormitorio dos"}, nil, dev, day, gv{dormitorio, 64}),
	}}
	if s := ScoreAnswer(q, a, want, other); !s.Correct() {
		t.Errorf("a complete single block was hidden by the merge: %+v", s)
	}

	// Ungrouped blocks for Salón and Jardín would merge into two rows with
	// an empty group, which an ungrouped expected value would combine.
	ungrouped := func(loc string, v float64) chat.DataBlock {
		return splitBlock("temperature.avg", []string{loc}, nil, nil, day, gv{map[string]string{}, v})
	}
	if got := mergedBlocks([]chat.DataBlock{ungrouped("Salón", 21.5), ungrouped("Jardín", 11)}); len(got) != 0 {
		t.Errorf("ungrouped blocks merged: %+v", got)
	}
}

// Kinds by filter or by naming every location of the kind, metrics
// that must not be queried, and the weather's source in the text.
func TestKindsAbsentAndSource(t *testing.T) {
	q := Question{ID: "x", Lang: "en", Status: []string{chat.StatusAnswered},
		Queries: []ExpectedQuery{{Metrics: []string{"temperature.avg"}, Kinds: []string{"indoor"}}}}
	for _, c := range []struct {
		name      string
		kinds     []string
		locations []string
		want      bool
	}{
		{"kind filter", []string{"indoor"}, nil, true},
		{"every indoor location", nil, []string{"Salón", "Dormitorio dos"}, true},
		{"one indoor location", nil, []string{"Salón"}, false},
		{"both kinds", []string{"indoor", "outdoor"}, nil, false},
		{"no filter", nil, nil, false},
	} {
		a := answer("en", "It was 21.5 °C.")
		a.Data[0].Interpreted.LocationKinds, a.Data[0].Interpreted.Locations = c.kinds, c.locations
		if s := ScoreAnswer(q, a, nil, other); s.Interpretation != c.want {
			t.Errorf("%s: %+v", c.name, s)
		}
	}

	q = Question{ID: "y", Lang: "en", Status: []string{chat.StatusAnswered}, Absent: []string{"weather_temperature"}, Source: true}
	a := answer("en", "It was 21.5 °C.")
	a.Data = append(a.Data, chat.DataBlock{Interpreted: chat.Interpretation{Metrics: []chat.MetricLabel{{Metric: "weather_temperature", Aggregation: "avg"}}}})
	if s := ScoreAnswer(q, a, nil, other); s.Interpretation || s.Cited {
		t.Errorf("the weather and a missing source passed: %+v", s)
	}
	a = answer("en", "It was 21.5 °C.\n\nWeather data according to Open-Meteo.")
	if s := ScoreAnswer(q, a, nil, other); !s.Interpretation || !s.Cited {
		t.Errorf("%+v", s)
	}
}

// A question without a place is correct by kind or, as its alternative, by
// location; values of the alternative's rows are checked too.
func TestAlternativeInterpretation(t *testing.T) {
	q := question(t, "no-place-es")
	q.Queries[0].Dates = [2]string{"2026-10-21", "2026-10-22"}
	q.Or.Queries[0].Dates = [2]string{"2026-10-21", "2026-10-22"}
	q.Or.Rows = expected
	byKind := []Row{{Group: "indoor", Value: 21.5}, {Group: "outdoor", Value: 11}}
	a := answer("es", "Ayer el Salón tuvo 21,5 °C y el Jardín 11,0 °C.")
	if s := ScoreAnswer(q, a, byKind, other); !s.Correct() {
		t.Fatalf("by location: %+v", s)
	}
	*a.Data[0].Rows[0].Values["temperature.avg"] = 25
	if s := ScoreAnswer(q, a, byKind, other); s.Correct() {
		t.Fatalf("wrong values passed: %+v", s)
	}
}

// A ranking: the text names the location with the highest value first, with
// that value; the winner's value given to another location, another winner,
// or a missing value fail. The template, which names no winner, must give
// every location its own value.
func TestRank(t *testing.T) {
	q := withDates(question(t, "warmest-last-week-en"))
	q.Queries[0].Dates = [2]string{"2026-10-21", "2026-10-22"}
	for _, c := range []struct {
		text   string
		status string
		ok     bool
	}{
		{"The warmest location on average last week was Salón with 21.5 °C.", chat.StatusAnswered, true},
		{"The Salón was the warmest (21.5 °C); the Jardín averaged 11.0 °C.", chat.StatusAnswered, true},
		{"The warmest location on average last week was Jardín with 21.5 °C.", chat.StatusAnswered, false},
		{"The warmest location on average last week was Jardín.", chat.StatusAnswered, false},
		{"The warmest location on average last week was Salón.", chat.StatusAnswered, false},
		{"The Jardín was colder than the Salón, which averaged 21.5 °C.", chat.StatusAnswered, false},
		{"• q1 · temperature average · Jardín: 11.0 °C\n• q1 · temperature average · Salón: 21.5 °C", chat.StatusRejectedFigures, true},
		{"• q1 · temperature average · Salón: 21.5 °C", chat.StatusRejectedFigures, false},
	} {
		a := answer("en", c.text)
		a.Status = c.status
		if s := ScoreAnswer(q, a, expected, other); s.Correct() != c.ok {
			t.Errorf("%q: correct %v, want %v: %q", c.text, s.Correct(), c.ok, s.Notes)
		}
	}
	// The lowest value, for a "min" ranking.
	q.Rank = "min"
	if s := ScoreAnswer(q, answer("en", "The coldest was the Jardín, at 11.0 °C."), expected, other); !s.Correct() {
		t.Errorf("min: %q", s.Notes)
	}
}

// Devices: each figure at its own device; swapped figures fail.
func TestDeviceCitations(t *testing.T) {
	q := question(t, "signal-en")
	in := chat.Interpretation{Metrics: []chat.MetricLabel{{Metric: "signal", Aggregation: "latest"}}, GroupBy: []string{"device"},
		Period: semantic.Interpreted{Grain: "day"}}
	d := chat.DataBlock{Interpreted: in, Units: map[string]string{"signal.latest": "dBm"}}
	want := []Row{{Group: "Sensor salón", Value: -60}, {Group: "Sensor jardín", Value: -82}}
	for _, r := range want {
		d.Rows = append(d.Rows, semantic.Row{Group: map[string]string{"device": r.Group}, Values: map[string]*float64{"signal.latest": f(r.Value)}})
	}
	a := chat.Answer{Status: chat.StatusAnswered, Data: []chat.DataBlock{d}}
	a.Text = "Sensor salón: -60 dBm, and Sensor jardín: -82 dBm."
	if s, c := Assess(q, a, want, other); !s.Correct() || c.Class() != CitationComplete {
		t.Fatalf("right answer: %+v, %+v", s, c)
	}
	a.Text = "Sensor salón: -82 dBm, and Sensor jardín: -60 dBm."
	if s, c := Assess(q, a, want, other); s.Correct() || c.Class() != CitationContradicting {
		t.Fatalf("swapped devices: %+v, %+v", s, c)
	}
	// "del X es V, del Y es W": the comma after a figure is not part of it.
	qb := question(t, "battery-es")
	d.Units = map[string]string{"battery.latest": "%"}
	d.Interpreted.Metrics = []chat.MetricLabel{{Metric: "battery", Aggregation: "latest"}}
	wantB := []Row{{Group: "Sensor dormitorio", Value: 64}, {Group: "Sensor jardín", Value: 15}}
	d.Rows = nil
	for _, r := range wantB {
		d.Rows = append(d.Rows, semantic.Row{Group: map[string]string{"device": r.Group}, Values: map[string]*float64{"battery.latest": f(r.Value)}})
	}
	b := chat.Answer{Status: chat.StatusAnswered, Data: []chat.DataBlock{d},
		Text: "El nivel de batería del Sensor dormitorio es 64 %, del Sensor jardín es 15 %."}
	if s, c := Assess(qb, b, wantB, other); !s.Correct() || c.Class() != CitationComplete {
		t.Fatalf("battery: %+v, %+v", s, c)
	}
}

// A count is given once: another number of hours in the text fails, and only
// the counts the data give are figures the text may hold.
func TestCountIsGivenOnce(t *testing.T) {
	q := question(t, "hours-above-en")
	q.Queries[0].Dates = [2]string{"2026-10-21", "2026-10-22"}
	in := chat.Interpretation{Metrics: []chat.MetricLabel{{Metric: "temperature", Aggregation: "avg"}}, Locations: []string{"Jardín"},
		Period: semantic.Interpreted{Start: "2026-10-21T00:00", End: "2026-10-22T00:00", Grain: "hour"}, Threshold: f(15)}
	d := chat.DataBlock{Interpreted: in, Units: map[string]string{"temperature.avg": "°C"}}
	for i, v := range []float64{14, 16, 17} {
		d.Rows = append(d.Rows, semantic.Row{Bucket: "2026-10-21T0" + string(rune('0'+i)) + ":00", Group: map[string]string{"location": "Jardín"},
			Values: map[string]*float64{"temperature.avg": f(v)}})
	}
	a := chat.Answer{Status: chat.StatusAnswered, Data: []chat.DataBlock{d}}
	a.Text = "The Jardín was above 15.0 °C for 2 hours, not 3 hours."
	if s := ScoreAnswer(q, a, []Row{{Group: "Jardín", Value: 2}}, other); s.Correct() || !slices.Contains(s.Notes, "text gives 3 hours, expected 2") {
		t.Fatalf("a second count passed: %+v", s)
	}
	// 0 is a number up to the rows', not a count of the data: invented.
	a.Text = "The Jardín was above 15.0 °C for 2 hours (0 in the night)."
	if s := ScoreAnswer(q, a, []Row{{Group: "Jardín", Value: 2}}, other); !slices.Contains(s.Invented, "0") {
		t.Fatalf("a count the data do not give passed: %+v", s)
	}
}

// The day the clocks go back, the repeated local hour is one row holding two
// real hours: above the threshold, it counts twice.
func TestCountRepeatedHour(t *testing.T) {
	q := question(t, "hours-above-en")
	q.Queries[0].Dates = [2]string{"2026-10-25", "2026-10-26"}
	in := chat.Interpretation{Metrics: []chat.MetricLabel{{Metric: "temperature", Aggregation: "avg"}}, Locations: []string{"Jardín"},
		Period: semantic.Interpreted{Start: "2026-10-25T00:00", End: "2026-10-26T00:00", Grain: "hour",
			RepeatedHours: []string{"2026-10-25T02:00"}}, Threshold: f(15)}
	d := chat.DataBlock{Interpreted: in, Units: map[string]string{"temperature.avg": "°C"}}
	for i, v := range []float64{14, 16, 17} {
		d.Rows = append(d.Rows, semantic.Row{Bucket: "2026-10-25T0" + string(rune('0'+i)) + ":00", Group: map[string]string{"location": "Jardín"},
			Values: map[string]*float64{"temperature.avg": f(v)}})
	}
	a := chat.Answer{Status: chat.StatusAnswered, Data: []chat.DataBlock{d}, Text: "The Jardín was above 15.0 °C for 3 hours."}
	if s := ScoreAnswer(q, a, []Row{{Group: "Jardín", Value: 3}}, other); !s.Correct() {
		t.Fatalf("%+v", s)
	}
	if s := ScoreAnswer(q, a, []Row{{Group: "Jardín", Value: 2}}, other); s.Results {
		t.Fatalf("the repeated hour counted once: %+v", s)
	}
}
