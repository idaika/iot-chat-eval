// Package semantic holds the semantic service's row and period types as the
// chat's answers carry them.
package semantic

import (
	"encoding/json"
	"fmt"
)

// Interpreted is the period as the service resolved it, in local time.
type Interpreted struct {
	Period        string   `json:"period"`
	Start         string   `json:"start"`
	End           string   `json:"end"`
	TimeZone      string   `json:"time_zone"`
	Grain         string   `json:"grain"`
	RepeatedHours []string `json:"repeated_hours"`
}

// Row is one bucket of one group: Group holds the group's dimensions
// (location, location_kind, device) and Values the metrics by key.
type Row struct {
	Bucket string
	Group  map[string]string
	Values map[string]*float64
}

// UnmarshalJSON reads the service's flat row: bucket, group dimensions, values.
func (r *Row) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	r.Group = map[string]string{}
	for k, v := range m {
		switch k {
		case "bucket":
			if err := json.Unmarshal(v, &r.Bucket); err != nil {
				return err
			}
		case "values":
			if err := json.Unmarshal(v, &r.Values); err != nil {
				return err
			}
		default:
			var s *string
			if err := json.Unmarshal(v, &s); err != nil {
				var n json.Number
				if err := json.Unmarshal(v, &n); err != nil {
					return fmt.Errorf("row field %s: %w", k, err)
				}
				str := n.String()
				s = &str
			}
			if s != nil {
				r.Group[k] = *s
			}
		}
	}
	return nil
}

// MarshalJSON writes the row back in the service's flat form.
func (r Row) MarshalJSON() ([]byte, error) {
	m := map[string]any{"bucket": r.Bucket, "values": r.Values}
	for k, v := range r.Group {
		m[k] = v
	}
	return json.Marshal(m)
}

// Coverage is the number of buckets with data of one series.
type Coverage struct {
	Group           map[string]string `json:"group"`
	Metric          string            `json:"metric"`
	BucketsWithData int               `json:"buckets_with_data"`
	Buckets         int               `json:"buckets"`
}
