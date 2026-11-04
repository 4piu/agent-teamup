package config

import (
	"errors"
	"time"
)

// CandidateRefresh is SCALEHOST's candidate_refresh_ms: the longest the host
// goes without reading an available app's conversation list in the background.
// Callers read the current document at each decision.
func (document Document) CandidateRefresh() (time.Duration, error) {
	if document.CandidateRefreshMs == nil {
		return 10 * time.Minute, nil
	}
	value := *document.CandidateRefreshMs
	if value < 60000 || value > 86400000 {
		return 0, errors.New("candidate_refresh_ms must be between 60000 and 86400000")
	}
	return time.Duration(value) * time.Millisecond, nil
}

// MaxCandidates is SCALEHOST's max_candidates: the most conversations listed
// per app in the capability report.
func (document Document) MaxCandidates() (int, error) {
	if document.MaxCandidatesSetting == nil {
		return 200, nil
	}
	value := *document.MaxCandidatesSetting
	if value < 1 || value > 200 {
		return 0, errors.New("max_candidates must be between 1 and 200")
	}
	return value, nil
}
