package conversations

import (
	"strings"
	"testing"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/judge"
	"github.com/idaika/iot-chat-eval/semantic"
)

// day is a query of metric over the local days [start, end).
func day(metric string, locations []string, kinds []string, start, end string) chat.Interpretation {
	return chat.Interpretation{Metrics: []chat.MetricLabel{{Metric: metric, Aggregation: "avg"}}, Locations: locations,
		LocationKinds: kinds, Period: semantic.Interpreted{Start: start + "T00:00", End: end + "T00:00", Grain: "day"}}
}

// Asked on Monday 2026-10-26 at 16:30, house time.
func exchange(lang, question, text string, qs ...chat.Interpretation) Exchange {
	return Exchange{ID: "x", AskedAt: "2026-10-26T15:30:00Z", TimeZone: "Europe/Madrid", Lang: lang, Question: question,
		Status: chat.StatusAnswered, Interpreted: qs, Text: text}
}

func checks(t *testing.T, e Exchange) []Flag {
	t.Helper()
	fs, err := Checks(e, judge.DefaultCatalog())
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

// Each local check flags its case and leaves the matching one alone.
func TestChecks(t *testing.T) {
	es, en := "La temperatura media fue de 18,2 °C el 25/10/2026.", "The average temperature was 18.2 °C on Oct 25, 2026."
	indoor := []string{"indoor"}
	for name, c := range map[string]struct {
		e    Exchange
		want string // "" for no flag
	}{
		"place named and queried": {exchange("es", "¿Qué temperatura hizo ayer en el salon?", es,
			day("temperature", []string{"Salón"}, indoor, "2026-10-25", "2026-10-26")), ""},
		"place named, another queried": {exchange("es", "¿Qué temperatura hizo ayer en el salon?", es,
			day("temperature", []string{"Jardín"}, []string{"outdoor"}, "2026-10-25", "2026-10-26")), "place: the question names Salón"},
		"place covered by its kind": {exchange("es", "¿Y en el Dormitorio dos ayer?", es,
			day("temperature", nil, indoor, "2026-10-25", "2026-10-26")), ""},
		"place not covered by the other kind": {exchange("en", "And the Jardín yesterday?", en,
			day("temperature", nil, indoor, "2026-10-25", "2026-10-26")), "place: the question names Jardín"},
		"place only in the weather": {exchange("es", "¿Qué temperatura hizo ayer en el jardín?", es,
			day("weather_temperature", nil, nil, "2026-10-25", "2026-10-26")), "place: the question names Jardín"},
		"yesterday read as yesterday": {exchange("en", "What was the temperature yesterday?", en,
			day("temperature", nil, nil, "2026-10-25", "2026-10-26")), ""},
		"yesterday read as the day before": {exchange("en", "What was the temperature yesterday?", en,
			day("temperature", nil, nil, "2026-10-24", "2026-10-25")), `period: "yesterday" is 2026-10-25; the queries cover 2026-10-24`},
		"last week Monday to Sunday": {exchange("es", "Humedad media de la semana pasada", es,
			day("humidity", nil, nil, "2026-10-19", "2026-10-26")), ""},
		"last week as the last 7 days": {exchange("es", "Humedad media de la semana pasada", es,
			day("humidity", nil, nil, "2026-10-20", "2026-10-27")), `period: "la semana pasada" is 2026-10-19 to 2026-10-25`},
		"last 3 days, today included": {exchange("es", "La media de los últimos 3 días", es,
			day("temperature", nil, nil, "2026-10-24", "2026-10-27")), ""},
		"last seven days, today left out": {exchange("en", "The last seven days, day by day", en,
			day("temperature", nil, nil, "2026-10-19", "2026-10-26")), `period: "the last seven days" is 2026-10-20 to 2026-10-26`},
		"last month": {exchange("en", "Rain last month?", en, day("precipitation", nil, nil, "2026-09-01", "2026-10-01")), ""},
		"before yesterday is not yesterday": {exchange("es", "¿Y anteayer?", es,
			day("temperature", nil, nil, "2026-10-24", "2026-10-25")), ""},
		"no period word": {exchange("es", "¿Y dos días antes?", es, day("temperature", nil, nil, "2026-10-22", "2026-10-23")), ""},
		"answer in the question's language": {exchange("es", "¿Qué temperatura hizo ayer?", es,
			day("temperature", nil, nil, "2026-10-25", "2026-10-26")), ""},
		"answer in the other language": {exchange("es", "¿Qué temperatura hizo ayer?", en,
			day("temperature", nil, nil, "2026-10-25", "2026-10-26")), "language: the question is in es"},
		"a bare figure has no language": {exchange("en", "Temperature yesterday?", "18,2 °C",
			day("temperature", nil, nil, "2026-10-25", "2026-10-26")), ""},
	} {
		fs := checks(t, c.e)
		switch {
		case c.want == "" && len(fs) > 0:
			t.Errorf("%s: flagged %v", name, fs)
		case c.want != "" && (len(fs) != 1 || !strings.HasPrefix(fs[0].String(), c.want)):
			t.Errorf("%s: %v, want one flag %q", name, fs, c.want)
		}
	}
	// A declined answer: only the language is checked.
	e := exchange("es", "¿Qué temperatura hace en el salon ahora?", "Lo siento, no puedo hacer eso.")
	e.Status = chat.StatusUnanswerable
	if fs := checks(t, e); len(fs) > 0 {
		t.Errorf("declined: %v", fs)
	}
}

func TestPeriodWordsOfLatest(t *testing.T) {
	// "now" has no period word; "hoy" with a latest query and no period is not checked.
	e := exchange("es", "¿Qué temperatura hay hoy en el salón?", "La temperatura es 21,0 °C.",
		chat.Interpretation{Metrics: []chat.MetricLabel{{Metric: "temperature", Aggregation: "latest"}}, Locations: []string{"Salón"}})
	if fs := checks(t, e); len(fs) > 0 {
		t.Errorf("latest without a period: %v", fs)
	}
}
