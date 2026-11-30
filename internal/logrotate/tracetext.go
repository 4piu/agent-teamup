package logrotate

// TraceUnrecorded stands for a reason a trace may not carry.
const TraceUnrecorded = "reason not recorded"

// traceApps and traceSentences are the fixed reasons Teamup's own code gives
// when a landing ends, each as "<App><sentence>". Anything else came from an
// app or a peer and may hold message or prompt text, names, tokens or paths.
var (
	traceApps      = []string{"Claude Code", "Codex", "Copilot", "OpenCode", "Antigravity"}
	traceSentences = []string{
		" stopped before taking the message.",
		" restarted before taking the message.",
		" needs you.",
	}
)

// TraceText returns a reason for a delivery trace line (connector.md §5,
// host.md §8, T-3). Only Teamup's own fixed reasons are written; any other
// reason, whatever its words, is replaced by TraceUnrecorded, so no content
// from outside can reach a trace. The reason itself reaches the problems log
// and Diagnostics where the code already reports it.
func TraceText(reason string) string {
	for _, app := range traceApps {
		for _, sentence := range traceSentences {
			if reason == app+sentence {
				return reason
			}
		}
	}
	return TraceUnrecorded
}
