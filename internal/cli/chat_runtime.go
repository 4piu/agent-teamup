package cli

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Keep independently dated items distinct: displaying one fresh model must
// not make an old shared quota window look freshly observed.
func humanRuntime(runtime map[string]any) string {
	var line strings.Builder
	appendItem := func(label, text string, item map[string]any) {
		if historical, _ := item["historical"].(bool); historical {
			label = "last_" + label
		}
		fmt.Fprintf(&line, " %s=%s@%v", label, text, item["observed_at"])
		if source, ok := item["source"].(string); ok {
			fmt.Fprintf(&line, "[%s]", source)
		}
	}
	if item, ok := runtime["model"].(map[string]any); ok {
		text := fmt.Sprintf("%q", item["id"])
		if item["effort"] != nil {
			text += fmt.Sprintf("/%q", item["effort"])
		}
		appendItem("model", text, item)
	}
	if item, ok := runtime["context"].(map[string]any); ok {
		used, usedOK := runtimeValue(item["used_tokens"])
		window, windowOK := runtimeValue(item["window_tokens"])
		text := "window unknown"
		if usedOK {
			text = fmt.Sprintf("%.0f tokens/window unknown", used)
		}
		if usedOK && windowOK && window > 0 {
			text = fmt.Sprintf("%.0f%%", used/window*100)
		}
		appendItem("context", text, item)
	}
	if windows, ok := runtime["limits"].([]any); ok {
		for _, raw := range windows {
			if item, ok := raw.(map[string]any); ok {
				text := fmt.Sprintf("%v:%v%%", item["kind"], item["used_percent"])
				if item["resets_at"] != nil {
					text += fmt.Sprintf(" reset=%v", item["resets_at"])
				}
				appendItem("limit", text, item)
			}
		}
	}
	if item, ok := runtime["branch"].(map[string]any); ok {
		appendItem("branch", fmt.Sprintf("%q", item["name"]), item)
	}
	return line.String()
}

func runtimeValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}
