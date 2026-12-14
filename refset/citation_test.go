package refset

import (
	"slices"
	"testing"

	"github.com/idaika/iot-chat-eval/chat"
)

// Yesterday's averages of house A, as the recorded runs have them.
var averages = map[string]float64{"Dormitorio dos": 19.68, "Salón": 21.744, "Jardín": 11.576}

func TestCitations(t *testing.T) {
	for _, c := range []struct {
		name, lang, text string
		want             map[string]float64
		skip             []string
		class            string
		mismatches       []string
	}{
		{name: "English answer", lang: chat.English, want: averages, class: CitationComplete,
			text: "The average temperature in Dormitorio dos yesterday was 19.7 °C, and in Salón it was 21.7 °C. The average temperature in Jardín was 11.6 °C."},
		{name: "English answer, figures swapped", lang: chat.English, want: averages, class: CitationContradicting,
			text: "The average temperature in Dormitorio dos yesterday was 21.7 °C, and in Salón it was 19.7 °C. The average temperature in Jardín was 11.6 °C.",
			mismatches: []string{
				"citation mismatch for Dormitorio dos, expected 19.7 °C, found 21.7 °C",
				"citation mismatch for Salón, expected 21.7 °C, found 19.7 °C"}},
		{name: "names swapped, figures in place", lang: chat.English, want: averages, class: CitationContradicting,
			text: "The average temperature in Salón yesterday was 19.7 °C, and in Dormitorio dos it was 21.7 °C. The average temperature in Jardín was 11.6 °C.",
			mismatches: []string{
				"citation mismatch for Dormitorio dos, expected 19.7 °C, found 21.7 °C",
				"citation mismatch for Salón, expected 21.7 °C, found 19.7 °C"}},
		{name: "pairs in another order", lang: chat.English, want: averages, class: CitationComplete,
			text: "In Jardín it was 11.6 °C. In Salón it was 21.7 °C, and in Dormitorio dos it was 19.7 °C."},
		{name: "a location opening the sentence, then a comma", lang: chat.English, want: averages, class: CitationComplete,
			text: "In Dormitorio dos it was 19.7 °C, and in Salón it was 21.7 °C. In Jardín, the average temperature was 11.6 °C."},
		{name: "server template, decimal comma", lang: chat.Spanish, want: averages, class: CitationComplete,
			text: "Estos son los datos de tu consulta:\nConsulta 1: el 25/10/2026\nConsulta 2: el 25/10/2026\n" +
				"• q1 · temperatura media · Dormitorio dos: 19,7 °C (25/10/2026)\n" +
				"• q1 · temperatura media · Salón: 21,7 °C (25/10/2026)\n" +
				"• q2 · temperatura media · Jardín: 11,6 °C (25/10/2026)"},
		{name: "server template, figures swapped", lang: chat.Spanish, want: averages, class: CitationContradicting,
			text: "• q1 · temperatura media · Dormitorio dos: 21,7 °C (25/10/2026)\n" +
				"• q1 · temperatura media · Salón: 19,7 °C (25/10/2026)\n" +
				"• q2 · temperatura media · Jardín: 11,6 °C (25/10/2026)",
			mismatches: []string{
				"citation mismatch for Dormitorio dos, expected 19,7 °C, found 21,7 °C",
				"citation mismatch for Salón, expected 21,7 °C, found 19,7 °C"}},
		{name: "template lines of other measures are not read", lang: chat.Spanish, want: averages, class: CitationComplete,
			skip: []string{"temperatura máxima", "temperatura mínima"},
			text: "• q1 · temperatura media · Dormitorio dos: 19,7 °C (25/10/2026)\n" +
				"• q1 · temperatura máxima · Dormitorio dos: 21,7 °C (25/10/2026)\n" +
				"• q1 · temperatura media · Salón: 21,7 °C (25/10/2026)\n" +
				"• q1 · temperatura mínima · Salón: 19,7 °C (25/10/2026)\n" +
				"• q2 · temperatura media · Jardín: 11,6 °C (25/10/2026)"},
		{name: "two locations in one Spanish sentence", lang: chat.Spanish, want: averages, class: CitationComplete,
			text: "Ayer en Dormitorio dos fue de 19,7 °C y en Salón de 21,7 °C. En Jardín fue de 11,6 °C."},
		{name: "two locations in one Spanish sentence, swapped", lang: chat.Spanish, want: averages, class: CitationContradicting,
			text: "Ayer en Dormitorio dos fue de 21,7 °C y en Salón de 19,7 °C. En Jardín fue de 11,6 °C.",
			mismatches: []string{
				"citation mismatch for Dormitorio dos, expected 19,7 °C, found 21,7 °C",
				"citation mismatch for Salón, expected 21,7 °C, found 19,7 °C"}},
		{name: "la del X fue de V", lang: chat.Spanish, want: map[string]float64{"Salón": 21.5, "Jardín": 14.3}, class: CitationComplete,
			text: "La temperatura media del Salón fue de 21,5 °C y la del Jardín fue de 14,3 °C. Por lo tanto, el Salón fue más cálido que el Jardín."},
		{name: "two locations with the same rounded value", lang: chat.Spanish, class: CitationComplete,
			want: map[string]float64{"Salón": 21.74, "Jardín": 21.66},
			text: "Salón: 21,7 °C. Jardín: 21,7 °C."},
		{name: "a name inside a longer one", lang: chat.Spanish, class: CitationComplete,
			want: map[string]float64{"Dormitorio": 1.7, "Dormitorio dos": 21.7},
			text: "Dormitorio dos: 21,7 °C. Dormitorio: 1,7 °C."},
		{name: "a figure inside a larger one is not read", lang: chat.Spanish, class: CitationContradicting,
			want: map[string]float64{"Dormitorio": 1.7, "Dormitorio dos": 21.7},
			text: "Dormitorio dos: 1,7 °C. Dormitorio: 21,7 °C.",
			mismatches: []string{
				"citation mismatch for Dormitorio dos, expected 21,7 °C, found 1,7 °C",
				"citation mismatch for Dormitorio, expected 1,7 °C, found 21,7 °C"}},
		{name: "figures before their locations are not tied", lang: chat.English, want: averages, class: CitationPartial,
			text: "Temperatures were 19.7 °C, 21.7 °C and 11.6 °C in Dormitorio dos, Salón and Jardín respectively."},
		{name: "figure leading the next location", lang: chat.English, want: averages, class: CitationPartial,
			text: "It was 21.7 °C in Salón and 19.7 °C in Dormitorio dos, and 11.6 °C in Jardín."},
		{name: "a list of locations, then their figures", lang: chat.Spanish, want: averages, class: CitationPartial,
			text: "Salón y Dormitorio dos: 21,7 °C y 19,7 °C. Jardín, 11,6 °C."},
		{name: "a wrong tie beside a right repetition", lang: chat.English, want: averages, class: CitationContradicting,
			text:       "In Salón it was 19.7 °C. Salón: 21.7 °C. Dormitorio dos: 19.7 °C. Jardín: 11.6 °C.",
			mismatches: []string{"citation mismatch for Salón, expected 21.7 °C, found 19.7 °C"}},
		{name: "another measure or a difference proves nothing", lang: chat.English, want: averages, class: CitationPartial,
			text: "Salón had a maximum of 19.7 °C. Dormitorio dos was 2.0 °C cooler. Jardín: 11.6 °C."},
		{name: "names without accents or capitals", lang: chat.English, want: averages, class: CitationComplete,
			text: "salon: 21.7 °C, DORMITORIO DOS: 19.7 °C; Jardin: 11.6 °C."},
		{name: "figures without their unit are not read", lang: chat.English, want: averages, class: CitationPartial,
			text: "Salón: 19.7. Dormitorio dos: 21.7. Jardín: 11.6 °C."},
	} {
		got := citations(c.lang, c.text, "°C", c.want, c.skip)
		var ms []string
		for _, m := range got.Mismatches {
			ms = append(ms, m.String())
		}
		slices.Sort(ms)
		want := slices.Sorted(slices.Values(c.mismatches))
		if got.Class() != c.class || !slices.Equal(ms, want) || got.Locations != len(c.want) {
			t.Errorf("%s: %s, %d of %d confirmed, %q; want %s, %q", c.name, got.Class(), got.Confirmed, got.Locations, ms, c.class, want)
		}
	}
}

// The check applies to one value per location or per device, for two or more
// of them: not to one location, kinds of place, series, or counts.
func TestCitationTargets(t *testing.T) {
	for _, c := range []struct {
		id    string
		rows  []Row
		apply bool
	}{
		{"avg-yesterday-es", []Row{{Group: "Salón", Value: 21.7}, {Group: "Jardín", Value: 11.6}}, true},
		{"compare-last-week-es", []Row{{Group: "Salón", Value: 21.5}, {Group: "Jardín", Value: 14.3}}, true},
		{"number-word-name-es", []Row{{Group: "Dormitorio dos", Value: 19.7}}, false},
		{"no-place-es", []Row{{Group: "indoor", Value: 20.7}, {Group: "outdoor", Value: 11.6}}, false},
		{"battery-es", []Row{{Group: "Sensor salón", Value: 87}, {Group: "Sensor jardín", Value: 15}}, true},
		{"daily-last-7-es", []Row{{Bucket: "2026-10-20", Group: "Jardín", Value: 11}, {Bucket: "2026-10-21", Group: "Jardín", Value: 12}}, false},
		{"hours-above-en", []Row{{Group: "Jardín", Value: 3}}, false},
		{"warmest-last-week-en", []Row{{Group: "Salón", Value: 21.5}, {Group: "Jardín", Value: 14.3}}, false}, // ranked, not cited
	} {
		if _, ok := citationTargets(question(t, c.id), c.rows); ok != c.apply {
			t.Errorf("%s: applies %v, want %v", c.id, ok, c.apply)
		}
	}
	// A location with two values in the period is not one value per location.
	if _, ok := citationTargets(question(t, "avg-yesterday-es"), []Row{{Group: "Salón", Value: 1}, {Group: "Salón", Value: 2}}); ok {
		t.Error("two values of one location apply")
	}
}

// Swapped figures fail the answer through the citation check alone, and the
// alternative reading by location is checked the same way.
func TestCitationInScore(t *testing.T) {
	q := withDates(question(t, "avg-yesterday-en"))
	s, c := Assess(q, answer("en", "On Oct 21, 2026 the Salón averaged 21.5 °C and the Jardín 11.0 °C, 10.5 °C less."), expected, other)
	if !s.Correct() || c.Class() != CitationComplete {
		t.Fatalf("right answer: %+v, %+v", s, c)
	}
	s, c = Assess(q, answer("en", "On Oct 21, 2026 the Salón averaged 11.0 °C and the Jardín 21.5 °C, 10.5 °C more."), expected, other)
	if s.Correct() || s.Cited || !s.Results || !s.Interpretation || len(s.Invented) != 0 || c.Class() != CitationContradicting ||
		!slices.Contains(s.Notes, "citation mismatch for Salón, expected 21.5 °C, found 11.0 °C") {
		t.Fatalf("swapped figures: %+v, %+v", s, c)
	}

	// By kind, the check does not apply; by location, the alternative, it does.
	q = question(t, "no-place-es")
	q.Queries[0].Dates = [2]string{"2026-10-21", "2026-10-22"}
	q.Or.Queries[0].Dates = q.Queries[0].Dates
	q.Or.Rows = expected
	byKind := []Row{{Group: "indoor", Value: 21.5}, {Group: "outdoor", Value: 11}}
	s, c = Assess(q, answer("es", "Ayer el Salón tuvo 21,5 °C y el Jardín 11,0 °C."), byKind, other)
	if !s.Correct() || c.Class() != CitationComplete {
		t.Fatalf("alternative by location: %+v, %+v", s, c)
	}
	// Swapped, neither reading is correct, and the first one is reported, as
	// for any wrong answer to a question with an alternative.
	if s := ScoreAnswer(q, answer("es", "Ayer el Salón tuvo 11,0 °C y el Jardín 21,5 °C."), byKind, other); s.Correct() {
		t.Fatalf("alternative, swapped: %+v", s)
	}

	// A refusal is not read.
	a := answer("en", "The Salón averaged 11.0 °C and the Jardín 21.5 °C.")
	a.Status = chat.StatusClarification
	if _, c := Assess(withDates(question(t, "avg-yesterday-en")), a, expected, other); c.Applicable {
		t.Errorf("a clarification is read: %+v", c)
	}
}
