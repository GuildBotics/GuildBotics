//go:build embed_supervisor

package client

import _ "embed"

//go:embed runner-supervisor.exe
var supervisorImage []byte
