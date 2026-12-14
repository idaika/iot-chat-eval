// Package chat holds the parts of IoT_B's chat answer that the scorer
// reads: the answer a user sees and how values are written. The agent
// itself is not part of this repository.
package chat

import "github.com/idaika/iot-chat-eval/semantic"

// Statuses of a turn.
const (
	StatusAnswered        = "answered"
	StatusClarification   = "clarification"
	StatusUnanswerable    = "unanswerable"
	StatusError           = "error"
	StatusQuota           = "quota"
	StatusRejectedFigures = "rejected_figures"
)

// Answer is what the user sees for a turn.
type Answer struct {
	ExchangeID     int64            `json:"exchange_id"`
	ConversationID string           `json:"conversation_id"`
	Status         string           `json:"status"`
	Text           string           `json:"text"`
	Interpreted    []Interpretation `json:"interpreted"`
	Data           []DataBlock      `json:"data"`
	UsedPct        float64          `json:"used_pct"`
}

// Interpretation is how one query was understood: names and the local
// period from the semantic service ("interpreted as").
type Interpretation struct {
	Metrics       []MetricLabel        `json:"metrics"`
	Locations     []string             `json:"locations"`
	LocationKinds []string             `json:"location_kinds"`
	GroupBy       []string             `json:"group_by"`
	Period        semantic.Interpreted `json:"period"`
	PeriodText    string               `json:"period_text"`
	// Threshold is the value of "time above" the model took from the
	// question, shown as interpretation.
	Threshold *float64 `json:"threshold"`
}

// MetricLabel is a metric with its aggregation, named for the language.
type MetricLabel struct {
	Metric      string `json:"metric"`
	Aggregation string `json:"aggregation"`
	Label       string `json:"label"`
}

// DataBlock is the data behind one query (the data card), without SQL.
type DataBlock struct {
	Interpreted Interpretation      `json:"interpreted"`
	Units       map[string]string   `json:"units"`
	Rows        []semantic.Row      `json:"rows"`
	Coverage    []semantic.Coverage `json:"coverage"`
	NewestData  map[string]*string  `json:"newest_data"`
	// Totals are the whole period's averages and sums, one row per group
	// with an empty bucket; absent when none was asked or it failed.
	Totals []semantic.Row `json:"totals,omitempty"`
}
