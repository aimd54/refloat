// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/notify"
)

type settingsEnv struct {
	t      *testing.T
	srv    *Server
	ts     *httptest.Server
	client *http.Client
}

func newSettingsEnv(t *testing.T) *settingsEnv {
	srv, ts, client := newTestEnv(t)
	resp := postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()
	return &settingsEnv{t, srv, ts, client}
}

func (e *settingsEnv) store(key, value string) {
	e.t.Helper()
	if err := e.srv.st.PutSettingRaw(key, json.RawMessage(value)); err != nil {
		e.t.Fatal(err)
	}
}

func (e *settingsEnv) stored(key string) string {
	e.t.Helper()
	m, err := e.srv.st.SettingsByPrefix(key)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(m[key])
}

func (e *settingsEnv) put(key, value string) (int, string) {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodPut, e.ts.URL+"/api/v1/settings/"+key, strings.NewReader(value))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func (e *settingsEnv) shown() (map[string]json.RawMessage, string) {
	e.t.Helper()
	resp, err := e.client.Get(e.ts.URL + "/api/v1/settings")
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil || resp.StatusCode != http.StatusOK {
		e.t.Fatalf("settings: status %d, %v: %s", resp.StatusCode, err, raw)
	}
	return out, string(raw)
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatalf("%v: %s", err, a)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return reflect.DeepEqual(x, y)
}

func runners(pairs ...string) string {
	list := []drill.RunnerProfile{}
	for i := 0; i < len(pairs); i += 2 {
		list = append(list, drill.RunnerProfile{Name: pairs[i], DockerHost: pairs[i+1]})
	}
	raw, _ := json.Marshal(map[string]any{"profiles": list})
	return string(raw)
}

func TestSettingsMaskAddresses(t *testing.T) {
	e := newSettingsEnv(t)
	for key, c := range map[string]struct{ stored, shown string }{
		"drill.runners": {
			runners("a", "tcp://bob:hunter2@h:1", "b", "tcp://h:2", "c", "tcp://localhost:12/hunter2@h:1"),
			runners("a", "tcp://bob:[REDACTED]@h:1", "b", "tcp://h:2", "c", "tcp://[REDACTED]"),
		},
		"drill.runner":     {`{"docker_host":"tcp://hunter2@h:1"}`, `{"docker_host":"tcp://[REDACTED]@h:1"}`},
		"collector.docker": {`{"enabled":false,"host":"tcp://bob:hunter2@h:1","interval_minutes":7}`, `{"enabled":false,"host":"tcp://bob:[REDACTED]@h:1","interval_minutes":7}`},
		"notify.ntfy":      {`{"url":"https://bob:hunter2@ntfy.internal","topic":"t"}`, `{"url":"https://bob:[REDACTED]@ntfy.internal","topic":"t"}`},
	} {
		e.store(key, c.stored)
		shown, body := e.shown()
		if !sameJSON(t, string(shown[key]), c.shown) || strings.Contains(body, "hun") {
			t.Errorf("%s: shown as %s", key, shown[key])
		}
		// What is shown can be saved again and changes nothing.
		if code, body := e.put(key, string(shown[key])); code != http.StatusOK || !sameJSON(t, e.stored(key), c.stored) {
			t.Errorf("%s sent back: status %d %s, stored %s", key, code, body, e.stored(key))
		}
	}
}

func TestSaveRunnersKeepsStoredAddresses(t *testing.T) {
	const a, b, maskedA, maskedB = "tcp://bob:hunter2@h:1", "tcp://eve:hunter3@h:2", "tcp://bob:[REDACTED]@h:1", "tcp://eve:[REDACTED]@h:2"
	stored := runners("a", a, "b", b, "c", "tcp://h:3")
	for _, c := range []struct{ name, in, want string }{
		{"added", runners("a", maskedA, "b", maskedB, "c", "tcp://h:3", "d", "tcp://h:4"), runners("a", a, "b", b, "c", "tcp://h:3", "d", "tcp://h:4")},
		{"renamed", runners("new", maskedA, "b", maskedB, "c", "tcp://h:3"), runners("new", a, "b", b, "c", "tcp://h:3")},
		{"reordered", runners("c", "tcp://h:3", "b", maskedB, "a", maskedA), runners("c", "tcp://h:3", "b", b, "a", a)},
		{"names swapped", runners("b", maskedA, "a", maskedB), runners("b", a, "a", b)},
		{"removed", runners("b", maskedB), runners("b", b)},
		{"all removed", runners(), runners()},
		{"address replaced", runners("a", "tcp://h:9", "b", maskedB), runners("a", "tcp://h:9", "b", b)},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSettingsEnv(t)
			e.store("drill.runners", stored)
			if code, body := e.put("drill.runners", c.in); code != http.StatusOK || !sameJSON(t, e.stored("drill.runners"), c.want) {
				t.Errorf("status %d %s, stored %s; want %s", code, body, e.stored("drill.runners"), c.want)
			}
		})
	}

	// Two addresses shown the same way: a new name could stand for either.
	e2 := newSettingsEnv(t)
	hidden := runners("x", "tcp://localhost:12/hunter2@h:1", "y", "tcp://localhost:13/hunter2@h:2")
	e2.store("drill.runners", hidden)
	const mask = "tcp://[REDACTED]"
	if code, body := e2.put("drill.runners", runners("new", mask)); code != http.StatusBadRequest || e2.stored("drill.runners") != hidden {
		t.Errorf("status %d %s, stored %s", code, body, e2.stored("drill.runners"))
	}
	if code, body := e2.put("drill.runners", runners("new", mask, "x", mask)); code != http.StatusOK ||
		!sameJSON(t, e2.stored("drill.runners"), runners("new", "tcp://localhost:13/hunter2@h:2", "x", "tcp://localhost:12/hunter2@h:1")) {
		t.Errorf("status %d %s, stored %s", code, body, e2.stored("drill.runners"))
	}

	// Equal masks: each runner keeps its own password.
	e := newSettingsEnv(t)
	twins := runners("x", "tcp://bob:one@h:1", "y", "tcp://bob:two@h:1")
	e.store("drill.runners", twins)
	if code, _ := e.put("drill.runners", runners("y", maskedA, "x", maskedA)); code != http.StatusOK ||
		!sameJSON(t, e.stored("drill.runners"), runners("y", "tcp://bob:two@h:1", "x", "tcp://bob:one@h:1")) {
		t.Errorf("status %d, stored %s", code, e.stored("drill.runners"))
	}
}

// TestHiddenPasswordStaysWithItsHost edits an address whose password is
// masked.
func TestHiddenPasswordStaysWithItsHost(t *testing.T) {
	e := newSettingsEnv(t)
	for _, c := range []struct{ key, stored, in, message string }{
		{"drill.runners", runners("a", "tcp://bob:hunter2@h:1"), runners("a", "tcp://bob:[REDACTED]@other:1"), "runner 1: the address changed while a part of it was hidden"},
		{"drill.runner", `{"docker_host":"tcp://bob:hunter2@h:1"}`, `{"docker_host":"tcp://bob:[REDACTED]@other:1"}`, "enter the whole address"},
		{"collector.docker", `{"host":"tcp://bob:hunter2@h:1"}`, `{"host":"tcp://bob:[REDACTED]@other:1"}`, "enter the whole address"},
		{"notify.ntfy", `{"url":"https://bob:hunter2@h","topic":"t"}`, `{"url":"https://bob:[REDACTED]@other","topic":"t"}`, "enter the hidden part again"},
	} {
		e.store(c.key, c.stored)
		code, body := e.put(c.key, c.in)
		if code != http.StatusBadRequest || !strings.Contains(body, c.message) || strings.Contains(body, "hunter2") {
			t.Errorf("%s: status %d: %s", c.key, code, body)
		}
		if got := e.stored(c.key); got != c.stored {
			t.Errorf("%s: stored %s", c.key, got)
		}
	}
	// ntfy receives a password, so a new one is accepted.
	const changed = `{"url":"https://bob:hunter3@other","topic":"t"}`
	if code, body := e.put("notify.ntfy", changed); code != http.StatusOK || !sameJSON(t, e.stored("notify.ntfy"), changed) {
		t.Errorf("new ntfy password: status %d %s, stored %s", code, body, e.stored("notify.ntfy"))
	}
}

func TestSaveRunnersValidates(t *testing.T) {
	e := newSettingsEnv(t)
	stored := runners("a", "tcp://h:1")
	e.store("drill.runners", stored)
	many := []string{}
	for i := range maxRunners + 1 {
		many = append(many, strings.Repeat("n", i+1), "tcp://h:1")
	}
	for _, c := range []struct{ in, message string }{
		{`"hunter2"`, "use the form"},
		{`null`, "use the form"},
		{`[]`, "use the form"},
		{`{}`, "use the form"},
		{`{"profiles":null}`, "use the form"},
		{`{"profiles":{"a":"tcp://bob:hunter2@h:1"}}`, "use the form"},
		{`{"profiles":["tcp://bob:hunter2@h:1"]}`, "use the form"},
		{`{"profiles":[{"name":"b","hunter2":"tcp://h:1"}]}`, "use the form"},
		{`{"profiles":[null]}`, "runner 1: a name is required"},
		{runners("a", "tcp://h:1", " ", "tcp://h:2"), "runner 2: a name is required"},
		{runners("a", "tcp://h:1", "a", "tcp://h:2"), "runner 2: another runner has this name"},
		{runners("b", "tcp://h:2", "b", "tcp://h:3"), "another runner has this name"},
		{runners("local", "tcp://h:2"), "is reserved"},
		{runners(strings.Repeat("n", 65), "tcp://h:2"), "longer than 64"},
		{runners("b\n", "tcp://h:2"), "name is not valid"},
		{runners("..", "tcp://h:2"), "name is not valid"},
		{runners("b", ""), "address is required"},
		{runners("b", "tcp://"+strings.Repeat("h", 255)+":1"), "longer than 255"},
		{runners("b", "tcp://bob:hunter2@h:2"), "cannot hold a user or a password"},
		{runners("b", "tcp://bob:hun/ter2@h:2"), "cannot hold a user or a password"},
		{runners("b", "tcp://hunter2@h:2"), "cannot hold a user or a password"},
		{runners("b", "bob:hunter2@h:2"), "cannot hold a user or a password"},
		{runners("b", "tcp://bob:hunter2"), "with the port"},
		{runners("b", "tcp://h"), "with the port"},
		{runners("b", "tcp://h:0"), "with the port"},
		{runners("b", "tcp://bob%3Ahunter2%40h:1"), "with the port"},
		{runners("b", "tcp://h:1/hunter2%40h"), "with the port"},
		{runners("b", "tcp://h:70000"), "with the port"},
		{runners("b", "tcp://:2375"), "with the port"},
		{runners("b", "tcp://h:1?token=hunter2"), "with the port"},
		{runners("b", "ssh://bob:hunter2@h"), "SSH tunnel"},
		{runners("b", "https://h:1"), "is not supported"},
		{runners("b", "h:2375"), "is not supported"},
		{runners("b", "unix://docker.sock"), "unix:///path/to/docker.sock"},
		{runners(many...), "at most 50"},
	} {
		code, body := e.put("drill.runners", c.in)
		if code != http.StatusBadRequest || !strings.Contains(body, c.message) || strings.Contains(body, "hun") {
			t.Errorf("%.120s: status %d: %s; want %q", c.in, code, body, c.message)
		}
		if got := e.stored("drill.runners"); got != stored {
			t.Fatalf("%.120s: stored %s", c.in, got)
		}
	}
	good := runners("drill box/1", "tcp://h:2375", "v6", "tcp://[::1]:2375/base", "sock", "unix:///run/a@b.sock")
	if code, body := e.put("drill.runners", good); code != http.StatusOK || !sameJSON(t, e.stored("drill.runners"), good) {
		t.Errorf("status %d %s, stored %s", code, body, e.stored("drill.runners"))
	}
	for _, in := range []string{`"x"`, `{"host":"tcp://h:1"}`, `{"docker_host":"h:1"}`} {
		if code, body := e.put("drill.runner", in); code != http.StatusBadRequest {
			t.Errorf("drill.runner %s: status %d %s", in, code, body)
		}
	}
	if code, _ := e.put("drill.runner", `{}`); code != http.StatusOK || e.stored("drill.runner") != "{}" {
		t.Errorf("the default engine: status %d, stored %s", code, e.stored("drill.runner"))
	}
}

// TestInvalidStoredRunners shows and repairs, one step at a time, lists
// that an earlier version accepted.
func TestInvalidStoredRunners(t *testing.T) {
	e := newSettingsEnv(t)
	for _, raw := range []string{`"hunter2"`, `[1]`, `{"profiles":"hunter2"}`, `{"profiles":null}`} {
		e.store("drill.runners", raw)
		shown, _ := e.shown()
		if !sameJSON(t, string(shown["drill.runners"]), runners()) {
			t.Errorf("%s shown as %s", raw, shown["drill.runners"])
		}
		if code, body := e.put("drill.runners", runners("a", "tcp://h:1")); code != http.StatusOK {
			t.Errorf("replacing %s: status %d %s", raw, code, body)
		}
	}

	e.store("drill.runners", `{"profiles":[{"name":"local","docker_host":"ssh://me@h"},null,{"name":"x","docker_host":5},{"name":"x","docker_host":"nonsense"},{"name":"ok","docker_host":"tcp://h:1","note":"n"}]}`)
	shown, _ := e.shown()
	list := []string{"local", "ssh://me@h", "", "", "x", "", "x", "nonsense", "ok", "tcp://h:1"}
	if !sameJSON(t, string(shown["drill.runners"]), runners(list...)) {
		t.Fatalf("shown as %s", shown["drill.runners"])
	}
	if code, body := e.put("drill.runners", runners(append(list, "new", "tcp://h:2")...)); code != http.StatusOK {
		t.Errorf("adding a runner: status %d %s", code, body)
	}
	if code, body := e.put("drill.runners", runners(append(list, "x", "tcp://h:2")...)); code != http.StatusBadRequest {
		t.Errorf("adding a taken name: status %d %s", code, body)
	}
	for ; len(list) > 0; list = list[2:] {
		if code, body := e.put("drill.runners", runners(list[2:]...)); code != http.StatusOK || !sameJSON(t, e.stored("drill.runners"), runners(list[2:]...)) {
			t.Errorf("removing %q: status %d %s, stored %s", list[0], code, body, e.stored("drill.runners"))
		}
	}
}

func TestNtfyURLs(t *testing.T) {
	for _, c := range []struct {
		url, shown string
		valid      bool
	}{
		{"https://bob:hunter2@h", "https://bob:[REDACTED]@h", true},
		{"https://me@example.com:hunter2@h", "https://me@example.com:[REDACTED]@h", true},
		{"https://hunter2@h", "https://[REDACTED]@h", true},
		{"http://h:8080/base", "http://h:8080/base", true},
		{"bob:hunter2@h", "bob:[REDACTED]@h", false},
		{"https:/bob:hunter2@h", "[REDACTED]", false},
		{"https://bo/b:hunter2@h", "https://[REDACTED]", false},
		{"https://bo[b:hunter2@h", "https://bo[b:[REDACTED]@h", false},
		{"https://bo b:hunter2@h", "https://bo b:[REDACTED]@h", false},
		{"https://h/hunter2@x", "https://[REDACTED]", false},
		{"https://h?auth=hunter2", "https://[REDACTED]", false},
		{"ftp://h", "ftp://h", false},
		{"https://", "https://", false},
	} {
		e := newSettingsEnv(t)
		raw, _ := json.Marshal(map[string]string{"url": c.url, "topic": "t"})
		code, body := e.put("notify.ntfy", string(raw))
		if (code == http.StatusOK) != c.valid || strings.Contains(body, "hunter2") {
			t.Errorf("%s: status %d %s", c.url, code, body)
		}
		if !c.valid && (code != http.StatusBadRequest || e.stored("notify.ntfy") != "") {
			t.Errorf("%s: status %d, stored %s", c.url, code, e.stored("notify.ntfy"))
		}
		e.store("notify.ntfy", string(raw))
		want, _ := json.Marshal(map[string]string{"url": c.shown, "topic": "t"})
		shown, _ := e.shown()
		if !sameJSON(t, string(shown["notify.ntfy"]), string(want)) {
			t.Errorf("%s: shown as %s", c.url, shown["notify.ntfy"])
		}
		if code, body := e.put("notify.ntfy", string(want)); code != http.StatusOK || !sameJSON(t, e.stored("notify.ntfy"), string(raw)) {
			t.Errorf("%s sent back: status %d %s, stored %s", c.url, code, body, e.stored("notify.ntfy"))
		}
	}
}

func TestUnknownSettings(t *testing.T) {
	e := newSettingsEnv(t)
	for _, key := range []string{"notify.ntfy.token", "drill.Runners", "drill.runners.", "collector.docker.host", "drill.runners%20", "drill.runners%2Fx", "drill.runners%00", "notify.", "status.collector.docker"} {
		if code, body := e.put(key, `"hunter2"`); code != http.StatusForbidden || !strings.Contains(body, "forbidden_key") {
			t.Errorf("%s: status %d %s", key, code, body)
		}
	}
	if all, err := e.srv.st.SettingsByPrefix(""); err != nil || len(all) != 0 {
		t.Errorf("stored %v, %v", all, err)
	}
	for _, key := range editableSettings {
		if _, checked := checkedSettings[key]; checked {
			continue
		}
		if code, body := e.put(key, `{}`); code != http.StatusOK || e.stored(key) != "{}" {
			t.Errorf("%s: status %d %s", key, code, body)
		}
	}

	// What an earlier version accepted is not shown, and a token goes.
	e.store("notify.ntfy.token", `"hunter2"`)
	e.store("metrics.scrape.token", `"hunter2"`)
	e.store("drill.Runners", `"hunter2"`)
	e.store("status.token", `"kept"`)
	shown, body := e.shown()
	if strings.Contains(body, "hunter2") || len(shown) == 0 {
		t.Errorf("shown %s", body)
	}
	before, _ := e.srv.st.SettingsByPrefix("")
	if err := e.srv.DeleteStrayTokens(); err != nil {
		t.Fatal(err)
	}
	after, _ := e.srv.st.SettingsByPrefix("")
	for key := range before {
		_, kept := after[key]
		if want := key != "notify.ntfy.token" && key != "metrics.scrape.token"; kept != want {
			t.Errorf("%s kept: %v", key, kept)
		}
	}
}

func TestNtfyTokenStaysWithItsServer(t *testing.T) {
	const first = `{"url":"https://bob:hunter2@h","topic":"t"}`
	for _, c := range []struct {
		name, stored, in string
		kept             bool
	}{
		{"same", first, `{"url":"https://bob:[REDACTED]@h","topic":"other"}`, true},
		{"path and password", first, `{"url":"https://eve:pw@H:443/base","topic":"t"}`, true},
		{"host", first, `{"url":"https://other","topic":"t"}`, false},
		{"scheme", first, `{"url":"http://h","topic":"t"}`, false},
		{"port", first, `{"url":"https://h:8443","topic":"t"}`, false},
		{"removed", first, `{"url":"","topic":"t"}`, false},
		{"unclear before", `{"url":"https://h/x@y","topic":"t"}`, `{"url":"https://h","topic":"t"}`, false},
		{"none before", `{}`, first, true},
		{"refused", first, `{"url":"ftp://other","topic":"t"}`, true},
	} {
		e := newSettingsEnv(t)
		e.store("notify.ntfy", c.stored)
		if err := e.srv.st.PutSecret(notify.TokenSecretKey, []byte("sealed")); err != nil {
			t.Fatal(err)
		}
		code, body := e.put("notify.ntfy", c.in)
		_, kept, err := e.srv.st.Secret(notify.TokenSecretKey)
		if err != nil || kept != c.kept || strings.Contains(body, `"token_deleted":true`) == c.kept || (code == http.StatusOK) != (c.name != "refused") {
			t.Errorf("%s: token kept %v, %v; status %d %s", c.name, kept, err, code, body)
		}
		if _, ok, _ := e.srv.st.Secret(notify.TokenSecretKey); !ok {
			if code, body := e.put("notify.ntfy", first); code != http.StatusOK || strings.Contains(body, `"token_deleted":true`) {
				t.Errorf("%s: without a token: status %d %s", c.name, code, body)
			}
		}
	}
}
