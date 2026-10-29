// Package protocol provides the committed public interface to runtime validators.
package protocol

import _ "embed"

// OpenAPIV1 is the canonical public API document shipped with this build.
//
//go:embed openapi-v1.json
var OpenAPIV1 []byte
