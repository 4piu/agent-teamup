package connectorchat

import "github.com/4piu/agent-teamup/internal/localruntime"

// PublishConfigFile publishes the closed and flushed connector config.
func PublishConfigFile(source, path string) error { return localruntime.ReplaceFile(source, path) }
