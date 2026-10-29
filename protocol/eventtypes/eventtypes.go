// Package eventtypes is the source-tracked registry for public durable events.
package eventtypes

import "sort"

// Resource describes the public resource carried by a durable event.
type Resource struct {
	Type         string
	IDPrefix     string
	VariableType bool
}

// Valid reports whether a registry entry unambiguously selects either a
// fixed resource envelope or the event's runtime-declared resource type.
func (resource Resource) Valid() bool {
	if resource.VariableType {
		return resource.Type == "" && resource.IDPrefix == ""
	}
	return resource.Type != ""
}

// Public is the complete registry of public durable event types. Keep entries
// sorted so generated/public schemas and black-box pins have a stable order.
var public = map[string]Resource{
	"channel.archived":                {Type: "channel", IDPrefix: "chn"},
	"channel.cohort.updated":          {Type: "channel", IDPrefix: "chn"},
	"channel.created":                 {Type: "channel", IDPrefix: "chn"},
	"channel.deleted":                 {Type: "channel", IDPrefix: "chn"},
	"channel.instructions.updated":    {Type: "channel", IDPrefix: "chn"},
	"channel.updated":                 {Type: "channel", IDPrefix: "chn"},
	"config.changed":                  {Type: "room", IDPrefix: "prj"},
	"host.updated":                    {Type: "host", IDPrefix: "svc"},
	"member.created":                  {Type: "member", IDPrefix: "mem"},
	"member.delivery_fence.updated":   {Type: "member", IDPrefix: "mem"},
	"member.dismissed":                {Type: "member", IDPrefix: "mem"},
	"member.enrolled":                 {Type: "member", IDPrefix: "mem"},
	"member.profile.updated":          {Type: "member", IDPrefix: "mem"},
	"member.session.detached":         {Type: "member", IDPrefix: "mem"},
	"member.updated":                  {Type: "member", IDPrefix: "mem"},
	"message.accepted":                {Type: "message", IDPrefix: "msg"},
	"message.mentions.updated":        {Type: "message", IDPrefix: "msg"},
	"message.question_batch.updated":  {Type: "message", IDPrefix: "msg"},
	"message.reactions.updated":       {Type: "message", IDPrefix: "msg"},
	"message.read_state.updated":      {Type: "message", IDPrefix: "msg"},
	"room.instructions.updated":       {Type: "room", IDPrefix: "prj"},
	"service.command.accepted":        {Type: "service_command", IDPrefix: "cmd"},
	"service.command.cancelled":       {Type: "service_command", IDPrefix: "cmd"},
	"service.command.cancelling":      {Type: "service_command", IDPrefix: "cmd"},
	"service.command.dispatched":      {Type: "service_command", IDPrefix: "cmd"},
	"service.command.failed":          {Type: "service_command", IDPrefix: "cmd"},
	"service.command.forced":          {Type: "service_command", IDPrefix: "cmd"},
	"service.command.outcome_unknown": {Type: "service_command", IDPrefix: "cmd"},
	"service.command.succeeded":       {Type: "service_command", IDPrefix: "cmd"},
	"service.enablement.updated":      {Type: "service", IDPrefix: "svc"},
	"service.resource.updated":        {VariableType: true},
	"service.resources.reset":         {Type: "service", IDPrefix: "svc"},
	"service.runtime.updated":         {Type: "service", IDPrefix: "svc"},
	"worker.command":                  {Type: "member", IDPrefix: "mem"},
	"worker.state":                    {Type: "member", IDPrefix: "mem"},
}

// ResourceFor returns the declared public resource envelope for eventType.
func ResourceFor(eventType string) (Resource, bool) {
	resource, ok := public[eventType]
	return resource, ok && resource.Valid()
}

// Names returns all public durable event names in lexical order.
func Names() []string {
	names := make([]string, 0, len(public))
	for name := range public {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
