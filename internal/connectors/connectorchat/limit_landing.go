package connectorchat

import (
	"slices"
)

// PlanLimitLanding gives owed mail the first use of the route's capacity.
// An unfinished waiting window keeps its cursor for the ordinary planner.
func PlanLimitLanding(summary LandingSummary, newest, owed []Message, rec DeliveryRecord, cfg LandingSettings, resume bool, size func(Prompt) int) LandingPlan {
	plan := LandingBatch{ID: cfg.BatchID, Attempt: cfg.Attempt, Through: rec.DeliveredThrough,
		InstructionsThrough: rec.InstructionsThrough, Shown: []string{}, Resume: resume}
	usage, err := usageLines(summary.Usage)
	if err != nil {
		return LandingPlan{Err: err}
	}
	plan.Usage = usage
	selected := make([]Message, 0, cfg.MessageCount)
	add := func(message Message) (bool, error) {
		if len(selected) == cfg.MessageCount {
			return false, nil
		}
		candidate := plan
		candidate.Shown = append(slices.Clone(plan.Shown), message.ID)
		_, err := RebuildLandingAttempt(candidate, append(selected, message), cfg, size)
		if err == ErrLandingRouteCapacity {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		plan = candidate
		selected = append(selected, message)
		return true, nil
	}
	for _, message := range owed {
		if _, err := add(message); err != nil {
			return LandingPlan{Err: err}
		}
	}
	if !resume && len(owed) > 0 && len(selected) == 0 {
		// The normal overflow rule hands over an inbox reminder when even
		// the first message doesn't fit, without settling the waiting window.
		plan.K = int64(len(owed))
		for _, m := range owed {
			if m.Priority == "urgent" {
				plan.V++
			}
		}
		prompt, err := RebuildLandingAttempt(plan, nil, cfg, size)
		return LandingPlan{Batch: &plan, Prompt: prompt, Err: err}
	}
	if len(selected) == len(owed) && summary.Count > 0 {
		ordinary := PlanLanding(summary, newest, rec, cfg, size)
		if ordinary.Err != nil && ordinary.Err != ErrLandingRouteCapacity {
			return ordinary
		}
		if ordinary.AdvanceOnly {
			plan.Through = summary.ThroughSequence
		} else if next := ordinary.Batch; next != nil {
			if next.K == 0 && len(selected)+len(next.Shown) <= cfg.MessageCount {
				candidate := *next
				candidate.Resume = resume
				candidate.Shown = append(slices.Clone(plan.Shown), next.Shown...)
				messages := append(slices.Clone(selected), newest...)
				if prompt, err := RebuildLandingAttempt(candidate, messages, cfg, size); err == nil {
					return LandingPlan{Batch: &candidate, Prompt: prompt}
				} else if err != ErrLandingRouteCapacity {
					return LandingPlan{Err: err}
				}
			}
			for _, message := range newest {
				if !slices.Contains(next.Shown, message.ID) {
					continue
				}
				if ok, err := add(message); err != nil {
					return LandingPlan{Err: err}
				} else if !ok {
					break
				}
			}
		}
	}
	if !resume && len(plan.Shown) == 0 {
		return LandingPlan{}
	}
	prompt, err := RebuildLandingAttempt(plan, selected, cfg, size)
	return LandingPlan{Batch: &plan, Prompt: prompt, Err: err}
}
