package connectorchat

import (
	"slices"
)

// PlanLimitLanding fits owed messages before new mail. An unfinished window
// keeps its cursor so the ordinary planner can still deliver it afterwards.
func PlanLimitLanding(summary LandingSummary, newest, owed []Message, rec DeliveryRecord, cfg LandingSettings, resume bool, size func(Prompt) int) LandingPlan {
	plan := LandingBatch{ID: cfg.BatchID, Attempt: cfg.Attempt, Through: rec.DeliveredThrough,
		InstructionsThrough: rec.InstructionsThrough, Shown: []string{}, Resume: resume}
	selected := make([]Message, 0, cfg.MessageCount)
	for _, message := range owed {
		if len(selected) == cfg.MessageCount {
			break
		}
		candidate := plan
		candidate.Shown = append(slices.Clone(plan.Shown), message.ID)
		_, err := RebuildLandingAttempt(candidate, append(selected, message), cfg, size)
		if err == ErrLandingRouteCapacity {
			// Try the later owed IDs as well, since a single message may
			// exceed the route's capacity on its own.
			continue
		}
		if err != nil {
			return LandingPlan{Err: err}
		}
		plan = candidate
		selected = append(selected, message)
	}
	if len(selected) == len(owed) && summary.Count > 0 && summary.Count <= int64(cfg.MessageCount-len(selected)) {
		// A combined landing settles this window only if every waiting
		// message is shown or was explicitly read ahead.
		ordinary := PlanLanding(summary, newest, rec, cfg, size)
		if ordinary.Err != nil {
			return ordinary
		}
		if ordinary.AdvanceOnly {
			plan.Through = summary.ThroughSequence
		} else if next := ordinary.Batch; next != nil && next.K == 0 {
			candidate := *next
			candidate.Resume = resume
			candidate.Shown = append(slices.Clone(plan.Shown), next.Shown...)

			for _, id := range next.Shown {
				for _, message := range newest {
					if message.ID == id {
						selected = append(selected, message)
						break
					}
				}
			}
			if prompt, err := RebuildLandingAttempt(candidate, selected, cfg, size); err == nil {
				return LandingPlan{Batch: &candidate, Prompt: prompt}
			} else if err != ErrLandingRouteCapacity {
				return LandingPlan{Err: err}
			}
		}
	}
	if !resume && len(plan.Shown) == 0 {
		return LandingPlan{}
	}
	prompt, err := RebuildLandingAttempt(plan, selected, cfg, size)
	return LandingPlan{Batch: &plan, Prompt: prompt, Err: err}
}
