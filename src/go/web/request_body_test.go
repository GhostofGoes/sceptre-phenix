package web

import (
	"net/http"
	"strings"
	"testing"
)

// A JSON body that gives a field two times is refused with 400, and the error names the field.
func TestRequestBodiesRefuseARepeatedField(t *testing.T) {
	const exp = contractExpPath

	for name, tt := range map[string]struct{ method, path, body string }{
		"create user":      {http.MethodPost, "/api/v1/users", `{"username":"carol","username":"dave"}`},
		"update user":      {http.MethodPatch, "/api/v1/users/bob", `{"first_name":"A","first_name":"B"}`},
		"create token":     {http.MethodPost, "/api/v1/users/bob/tokens", `{"lifetime":"1h","lifetime":"2h"}`},
		"open in WebShark": {http.MethodPost, exp + "/webshark", `{"path":"a.log","path":"a.pcap"}`},
		"capture token":    {http.MethodPost, exp + "/captureTokens", `{"operations":["view"],"path":"a.log","path":"a.pcap"}`},
		"runtime setting":  {http.MethodPut, "/api/v1/runtimeSettings/log.level", `{"value":"debug","value":"info"}`},
		"minimega command": {http.MethodPost, "/api/v1/minimega/commands", `{"command":"version","command":"host"}`},
		"VM actions":       {http.MethodPost, exp + "/vms/actions", `{"action":"stop","action":"start","vms":["test-vm"]}`},
		"delete configs":   {http.MethodPost, "/api/v1/configs/delete", `{"kind":"image","kind":"topology"}`},
		"link quality":     {http.MethodPut, exp + "/vms/" + contractVM + "/interfaces/0/qos", `{"loss":"1","loss":"2"}`},
		"delete files":     {http.MethodPost, exp + "/files/delete", `{"paths":["a.log"],"paths":["a.pcap"]}`},
		"VLAN check":       {http.MethodPost, "/api/v1/vlans/check", `{"experiment":"test-experiment","aliases":{"EXP_1":100,"EXP_1":101}}`},
		"VLAN alias":       {http.MethodPut, exp + "/vlans/aliases/EXP_1", `{"id":105,"id":106}`},
		"VLAN range":       {http.MethodPut, exp + "/vlans/range", `{"min":100,"max":199,"max":299}`},
		"role":             {http.MethodPost, "/api/v1/roles", `{"name":"a","name":"b","policies":[]}`},
	} {
		t.Run(name, func(t *testing.T) {
			useContractFixture(t)
			server := serveContractAs(t, adminRole(), nil).URL

			resp := do(t, tt.method, server+tt.path, tt.body)
			body := readBody(t, resp)

			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "duplicate object member name") {
				t.Errorf("%s %s %s = %d %s, want %d and an error about the repeated name",
					tt.method, tt.path, tt.body, resp.StatusCode, body, http.StatusBadRequest)
			}
		})
	}
}
