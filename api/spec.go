// Package apispec embeds the OpenAPI document, the source of truth for the REST API.
package apispec

import _ "embed"

//go:embed openapi.yaml
var Spec []byte
