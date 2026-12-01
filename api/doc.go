package api

import _ "embed"

// OpenAPI is the checked-in OpenAPI 3 document for the /v1 HTTP API.
//
//go:embed openapi.yaml
var OpenAPI []byte
