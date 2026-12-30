package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// A JSON body that gives a field two times is refused with 400, and the error names the field.
func TestRequestBodiesRefuseARepeatedField(t *testing.T) {
	const exp = contractExpPath

	for name, tt := range map[string]struct{ method, path, body, field string }{
		"create user":      {http.MethodPost, "/api/v1/users", `{"username":"carol","username":"dave"}`, "username"},
		"update user":      {http.MethodPatch, "/api/v1/users/bob", `{"first_name":"A","first_name":"B"}`, "first_name"},
		"create token":     {http.MethodPost, "/api/v1/users/bob/tokens", `{"lifetime":"1h","lifetime":"2h"}`, "lifetime"},
		"open in WebShark": {http.MethodPost, exp + "/webshark", `{"path":"a.log","path":"a.pcap"}`, "path"},
		"capture token": {
			http.MethodPost, exp + "/captureTokens", `{"operations":["view"],"path":"a.log","path":"a.pcap"}`, "path",
		},
		"runtime setting":  {http.MethodPut, "/api/v1/runtimeSettings/log.level", `{"value":"debug","value":"info"}`, "value"},
		"minimega command": {http.MethodPost, "/api/v1/minimega/commands", `{"command":"version","command":"host"}`, "command"},
		"VM actions":       {http.MethodPost, exp + "/vms/actions", `{"action":"stop","action":"start","vms":["test-vm"]}`, "action"},
		"delete configs":   {http.MethodPost, "/api/v1/configs/delete", `{"kind":"image","kind":"topology"}`, "kind"},
		"link quality":     {http.MethodPut, exp + "/vms/" + contractVM + "/interfaces/0/qos", `{"loss":"1","loss":"2"}`, "loss"},
		"delete files":     {http.MethodPost, exp + "/files/delete", `{"paths":["a.log"],"paths":["a.pcap"]}`, "paths"},
		"VLAN check": {
			http.MethodPost, "/api/v1/vlans/check", `{"experiment":"test-experiment","aliases":{"EXP_1":100,"EXP_1":101}}`, "EXP_1",
		},
		"VLAN alias": {http.MethodPut, exp + "/vlans/aliases/EXP_1", `{"id":105,"id":106}`, "id"},
		"VLAN range": {http.MethodPut, exp + "/vlans/range", `{"min":100,"max":199,"max":299}`, "max"},
		"role":       {http.MethodPost, "/api/v1/roles", `{"name":"a","name":"b","policies":[]}`, "name"},
	} {
		t.Run(name, func(t *testing.T) {
			useContractFixture(t)
			server := serveContractAs(t, adminRole(), nil).URL

			resp := do(t, tt.method, server+tt.path, tt.body)
			body := readBody(t, resp)

			// The answer is JSON, so the quotes of the error are escaped in it.
			want := `duplicate object member name \"` + tt.field + `\"`
			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, want) {
				t.Errorf("%s %s %s = %d %s, want %d and %s",
					tt.method, tt.path, tt.body, resp.StatusCode, body, http.StatusBadRequest, want)
			}
		})
	}
}

// A JSON body that has a second value after its value is refused with 400, also when the first value alone is valid.
func TestRequestBodiesRefuseASecondValue(t *testing.T) {
	const (
		exp   = contractExpPath
		files = `{"paths":["a.log"]}`
	)

	for name, tt := range map[string]struct{ method, path, body string }{
		"open in WebShark": {http.MethodPost, exp + "/webshark", `{"path":"a.pcap"}`},
		"capture token":    {http.MethodPost, exp + "/captureTokens", `{"operations":["view"],"path":"a.pcap"}`},
		"runtime setting":  {http.MethodPut, "/api/v1/runtimeSettings/log.level", `{"value":"debug"}`},
		"minimega command": {http.MethodPost, "/api/v1/minimega/commands", `{"command":"version"}`},
		"VM actions":       {http.MethodPost, exp + "/vms/actions", `{"action":"start","vms":["test-vm"]}`},
		"delete configs":   {http.MethodPost, "/api/v1/configs/delete", `{"kind":"topology"}`},
		"link quality":     {http.MethodPut, exp + "/vms/" + contractVM + "/interfaces/0/qos", `{"loss":"1"}`},
		"delete files":     {http.MethodPost, exp + "/files/delete", files},
		"archive files":    {http.MethodPost, exp + "/files/archive", files},
		"download files":   {http.MethodPost, exp + "/files/download", files},
		"VLAN check":       {http.MethodPost, "/api/v1/vlans/check", `{"experiment":"test-experiment","aliases":{"EXP_1":100}}`},
		"VLAN alias":       {http.MethodPut, exp + "/vlans/aliases/EXP_1", `{"id":105}`},
		"VLAN range":       {http.MethodPut, exp + "/vlans/range", `{"min":100,"max":199}`},
	} {
		t.Run(name, func(t *testing.T) {
			useContractFixture(t)
			server := serveContractAs(t, adminRole(), nil).URL

			resp := do(t, tt.method, server+tt.path, tt.body+" {}")
			body := readBody(t, resp)

			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "unexpected trailing content: {}") {
				t.Errorf("%s %s %s {} = %d %q, want %d and an error about the second value",
					tt.method, tt.path, tt.body, resp.StatusCode, body, http.StatusBadRequest)
			}
		})
	}
}

// Each route that takes a JSON config refuses one that gives a key two times, and the cause names the key.
func TestConfigBodiesRefuseARepeatedKey(t *testing.T) {
	config := strings.Replace(configsTopology("lab"), `"spec":`, `"spec":{},"spec":`, 1)

	upload, err := json.Marshal(map[string]string{"content": config})
	if err != nil {
		t.Fatalf("json.Marshal(upload) error = %v", err)
	}

	for name, tt := range map[string]struct {
		method, path, body string
		status             int
		message            string
	}{
		"create": {http.MethodPost, "/api/v1/configs", config, http.StatusBadRequest, "invalid formatting"},
		"update": {http.MethodPut, "/api/v1/configs/topology/demo", config, http.StatusBadRequest, "unable to parse request"},
		"workflow": {
			http.MethodPost, "/api/v1/workflow/configs/main", config, http.StatusBadRequest, "unable to parse JSON config",
		},
		"Builder upload": {
			http.MethodPost, "/api/v1/builder/generate", string(upload), http.StatusUnprocessableEntity,
			"the config file is not valid JSON or YAML",
		},
	} {
		t.Run(name, func(t *testing.T) {
			useContractFixture(t)
			server := serveContractAs(t, adminRole(), nil).URL

			resp := do(t, tt.method, server+tt.path, tt.body, "Content-Type", mimeJSON)
			raw := readBody(t, resp)

			var got struct {
				Message string `json:"message"`
				Cause   string `json:"cause"`
			}
			if err := json.Unmarshal([]byte(raw), &got); err != nil {
				t.Fatalf("%s %s = %d %s, not a JSON error: %v", tt.method, tt.path, resp.StatusCode, raw, err)
			}

			if resp.StatusCode != tt.status || got.Message != tt.message {
				t.Errorf("%s %s of a config with two specs = %d %q, want %d %q",
					tt.method, tt.path, resp.StatusCode, got.Message, tt.status, tt.message)
			}

			if want := `duplicate object member name "spec"`; !strings.Contains(got.Cause, want) {
				t.Errorf("%s %s of a config with two specs: cause = %q, want one with %q", tt.method, tt.path, got.Cause, want)
			}
		})
	}
}
