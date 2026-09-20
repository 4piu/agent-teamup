package chat

import (
	"math"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func createRateScope(role session.Role, memberID string) string {
	if role == session.RoleOperator {
		return "operator"
	}
	return "member:" + memberID
}

type tokenBucket struct {
	tokens      float64
	last        time.Time
	initialized bool
}

type bucketRule struct {
	burst     float64
	perMinute float64
}

type commandRateLimiter struct {
	createActorRule    bucketRule
	createProjectRule  bucketRule
	commandAgentRule   bucketRule
	commandProjectRule bucketRule

	createActors   map[string]tokenBucket
	createProject  tokenBucket
	commandAgents  map[string]tokenBucket
	commandProject tokenBucket
}

func newCommandRateLimiter(limits RateLimits) *commandRateLimiter {
	return &commandRateLimiter{
		createActorRule:    bucketRule{burst: float64(limits.CreateActorBurst), perMinute: float64(limits.CreateActorPerMinute)},
		createProjectRule:  bucketRule{burst: float64(limits.CreateProjectBurst), perMinute: float64(limits.CreateProjectPerMinute)},
		commandAgentRule:   bucketRule{burst: float64(limits.CommandAgentBurst), perMinute: float64(limits.CommandAgentPerMinute)},
		commandProjectRule: bucketRule{burst: float64(limits.CommandProjectBurst), perMinute: float64(limits.CommandProjectPerMinute)},
		createActors:       make(map[string]tokenBucket), commandAgents: make(map[string]tokenBucket),
	}
}

func (limiter *commandRateLimiter) chargeCreate(now time.Time, actorScope string) error {
	actor := limiter.createActors[actorScope]
	actor, actorOK, actorRetry := previewCharge(actor, limiter.createActorRule, now)
	project, projectOK, projectRetry := previewCharge(limiter.createProject, limiter.createProjectRule, now)
	if !actorOK || !projectOK {
		scope, retry := "actor", actorRetry
		if !projectOK && (actorOK || projectRetry > retry) {
			scope, retry = "project", projectRetry
		}
		return &RateLimitError{Scope: scope, RetryAfter: retry}
	}
	limiter.createActors[actorScope] = actor
	limiter.createProject = project
	return nil
}

func (limiter *commandRateLimiter) chargeCommand(now time.Time, memberID string) error {
	agent := limiter.commandAgents[memberID]
	agent, agentOK, agentRetry := previewCharge(agent, limiter.commandAgentRule, now)
	project, projectOK, projectRetry := previewCharge(limiter.commandProject, limiter.commandProjectRule, now)
	if !agentOK || !projectOK {
		scope, retry := "agent", agentRetry
		if !projectOK && (agentOK || projectRetry > retry) {
			scope, retry = "project", projectRetry
		}
		return &RateLimitError{Scope: scope, RetryAfter: retry}
	}
	limiter.commandAgents[memberID] = agent
	limiter.commandProject = project
	return nil
}

func previewCharge(bucket tokenBucket, rule bucketRule, now time.Time) (tokenBucket, bool, time.Duration) {
	if !bucket.initialized {
		bucket = tokenBucket{tokens: rule.burst, last: now, initialized: true}
	} else if elapsed := now.Sub(bucket.last); elapsed > 0 {
		bucket.tokens = math.Min(rule.burst, bucket.tokens+elapsed.Minutes()*rule.perMinute)
		bucket.last = now
	}
	if bucket.tokens+1e-12 < 1 {
		missing := 1 - bucket.tokens
		retry := time.Duration(math.Ceil(missing / rule.perMinute * float64(time.Minute)))
		if retry < time.Nanosecond {
			retry = time.Nanosecond
		}
		return bucket, false, retry
	}
	bucket.tokens--
	return bucket, true, 0
}
