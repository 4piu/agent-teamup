// Package limits holds the size limits that the core and the plugins that talk to it must agree on, so neither side keeps
// a copy that can drift.
package limits

// MaxServiceCommandJSONBytes is the largest result, in bytes as sent, that the core accepts for one service command. A
// plugin shapes its results to fit it; the core refuses anything larger.
const MaxServiceCommandJSONBytes = 256 << 10

// MaxServiceCommandReportRequestBytes is the largest request body, in bytes as sent, that the core reads for one
// service-command report: the result limit plus room for the report's own fields. A larger body is refused unread.
const MaxServiceCommandReportRequestBytes = MaxServiceCommandJSONBytes + 8<<10
