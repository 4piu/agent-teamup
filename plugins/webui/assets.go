package webui

import "embed"

//go:embed assets/index.html assets/app.js assets/app.css assets/favicon.png assets/apple-touch-icon.png
//go:embed frontend/src/locales/zh.json frontend/src/locales/fr.json frontend/src/locales/ru.json frontend/src/locales/es.json frontend/src/locales/ar.json
var assets embed.FS
