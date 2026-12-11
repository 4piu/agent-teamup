package configprovider

import "github.com/4piu/agent-teamup/internal/project"

func ensureRoot(path string) error { return project.MakePrivateDirectoryIfAbsent(path) }

func syncDir(string) error { return nil }
