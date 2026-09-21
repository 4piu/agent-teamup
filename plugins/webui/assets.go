package webui

import "embed"

//go:embed assets/index.html assets/app.js assets/app.css
var assets embed.FS
