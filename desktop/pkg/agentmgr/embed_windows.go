//go:build windows

package agentmgr

import _ "embed"

//go:embed bin/taklan-agent.exe
var embeddedAgentBinary []byte
