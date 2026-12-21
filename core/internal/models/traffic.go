package models

// Traffic is a cumulative UTC calendar month snapshot. PreviousBytes
// finalizes a delayed rotation without applying it to the current quota.
type Traffic struct {
	Month         string           `json:"month"`
	Bytes         int64            `json:"bytes"`
	Sites         map[string]int64 `json:"sites,omitempty"`
	PreviousBytes int64            `json:"-"`
}
