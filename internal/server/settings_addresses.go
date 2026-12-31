// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/notify"
	"github.com/aimd54/refloat/internal/secret"
)

const (
	maxRunners       = 50
	maxRunnerName    = 64  // characters
	maxDockerAddress = 255 // bytes
	maxServerURL     = 2048
)

// The settings that hold an address. shownSettings returns the value for
// display, with a password masked. checkedSettings returns the value to
// store, or an error for the user that never quotes the value: an address
// sent back as it was shown keeps the stored one.
var (
	shownSettings = map[string]func(stored json.RawMessage) json.RawMessage{
		"drill.runners":    showRunners,
		"drill.runner":     showLocalRunner,
		"collector.docker": showDockerCollector,
		"notify.ntfy":      showNtfy,
	}
	checkedSettings = map[string]func(in, stored json.RawMessage) (json.RawMessage, error){
		"drill.runners":    checkRunners,
		"drill.runner":     checkLocalRunner,
		"collector.docker": checkDockerCollector,
		"notify.ntfy":      checkNtfy,
	}
)

type localRunner struct {
	DockerHost string `json:"docker_host,omitempty"`
}

type dockerCollector struct {
	Enabled         *bool  `json:"enabled,omitempty"`
	Host            string `json:"host,omitempty"`
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
}

// readStored decodes what fits a stored value, as its readers do.
func readStored[T any](raw json.RawMessage) T {
	var v T
	_ = json.Unmarshal(raw, &v)
	return v
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err) // plain structs of strings and numbers
	}
	return raw
}

// decodeSetting reads a JSON object into dst. strict refuses fields that
// dst does not have.
func decodeSetting(in json.RawMessage, dst any, strict bool) bool {
	if !bytes.HasPrefix(bytes.TrimSpace(in), []byte("{")) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(in))
	if strict {
		dec.DisallowUnknownFields()
	}
	return dec.Decode(dst) == nil
}

type runnerList struct {
	Profiles []drill.RunnerProfile `json:"profiles"`
}

func showRunners(raw json.RawMessage) json.RawMessage {
	list := runnerList{Profiles: []drill.RunnerProfile{}}
	for _, p := range readStored[runnerList](raw).Profiles {
		p.DockerHost = secret.MaskServer(p.DockerHost)
		list.Profiles = append(list.Profiles, p)
	}
	return mustJSON(list)
}

// checkRunners validates the runners that are new or changed. One that is
// stored already stays accepted, so an invalid one does not prevent
// changes to the others.
func checkRunners(in, raw json.RawMessage) (json.RawMessage, error) {
	var list runnerList
	if !decodeSetting(in, &list, true) || list.Profiles == nil {
		return nil, errors.New(`use the form {"profiles": [{"name": "drill-box", "docker_host": "tcp://host:2375"}]}`)
	}
	stored := readStored[runnerList](raw).Profiles
	if len(list.Profiles) > max(maxRunners, len(stored)) {
		return nil, fmt.Errorf("there can be at most %d runners", maxRunners)
	}

	// Each stored runner is matched once, first by name and address, then
	// by address alone, which a renamed runner keeps. An address shown the
	// same way for different runners identifies none of them.
	used := make([]bool, len(stored))
	unchanged := make([]bool, len(list.Profiles))
	sameAddress := make([]bool, len(list.Profiles))
	for _, byName := range []bool{true, false} {
		for i := range list.Profiles {
			p := &list.Profiles[i]
			if sameAddress[i] {
				continue
			}
			match := -1
			for j, old := range stored {
				if used[j] || p.DockerHost != secret.MaskServer(old.DockerHost) || byName && p.Name != old.Name {
					continue
				}
				if match < 0 {
					match = j
				} else if !byName && old.DockerHost != stored[match].DockerHost {
					match = -1
					break
				}
			}
			if match >= 0 {
				p.DockerHost = stored[match].DockerHost
				used[match], unchanged[i], sameAddress[i] = true, byName, true
			}
		}
	}

	count := map[string]int{}
	for _, p := range list.Profiles {
		count[p.Name]++
	}
	for i, p := range list.Profiles {
		if unchanged[i] {
			continue
		}
		err := checkRunnerName(p.Name)
		if err == nil && count[p.Name] > 1 {
			err = errors.New("another runner has this name")
		}
		if err == nil && !sameAddress[i] {
			err = checkDockerAddress(p.DockerHost)
		}
		if err != nil {
			return nil, fmt.Errorf("runner %d: %w", i+1, err)
		}
	}
	return mustJSON(list), nil
}

func checkRunnerName(name string) error {
	switch {
	case strings.TrimSpace(name) == "":
		return errors.New("a name is required")
	case name == drill.LocalRunner:
		return errors.New(`the name "local" is reserved for the default runner`)
	case utf8.RuneCountInString(name) > maxRunnerName:
		return fmt.Errorf("the name is longer than %d characters", maxRunnerName)
	case name != strings.TrimSpace(name), strings.ContainsFunc(name, unicode.IsControl), name == ".", name == "..":
		return errors.New("the name is not valid: use letters and digits")
	}
	return nil
}

// checkDockerAddress accepts the address forms the Docker client can use.
func checkDockerAddress(addr string) error {
	scheme, rest, _ := strings.Cut(addr, "://")
	switch {
	case addr == "":
		return errors.New("a Docker host address is required")
	case strings.Contains(addr, secret.Redacted):
		return errors.New("the address changed while a part of it was hidden: enter the whole address, without a user or a password")
	case len(addr) > maxDockerAddress:
		return fmt.Errorf("the Docker host address is longer than %d characters", maxDockerAddress)
	case scheme == "ssh":
		return errors.New("ssh:// addresses are not supported: open an SSH tunnel to the drill proxy and use the tunnel's tcp:// address")
	case scheme == "unix":
		if len(rest) < 2 || rest[0] != '/' || strings.ContainsFunc(rest, unicode.IsControl) {
			return errors.New("the socket address is not valid: use the form unix:///path/to/docker.sock")
		}
		return nil
	case strings.Contains(addr, "@"):
		return errors.New("a Docker host address cannot hold a user or a password, which Docker does not send: use the form tcp://host:2375")
	case scheme == "tcp":
		u, err := url.Parse(addr)
		if err == nil && u.Hostname() != "" && secret.ClearServer(addr) {
			if port, err := strconv.ParseUint(u.Port(), 10, 16); err == nil && port > 0 {
				return nil
			}
		}
		return errors.New("the Docker host address is not valid: use the form tcp://host:2375, with the port")
	}
	return errors.New("the Docker host address is not supported: use the form tcp://host:2375 or unix:///path/to/docker.sock")
}

// keepDockerAddress returns the stored address for one sent back as it was
// shown, and checks any other. An empty one selects the default engine.
func keepDockerAddress(in, stored string) (string, error) {
	if in == secret.MaskServer(stored) {
		return stored, nil
	}
	if in == "" {
		return "", nil
	}
	if err := checkDockerAddress(in); err != nil {
		return "", err
	}
	return in, nil
}

func showLocalRunner(raw json.RawMessage) json.RawMessage {
	v := readStored[localRunner](raw)
	v.DockerHost = secret.MaskServer(v.DockerHost)
	return mustJSON(v)
}

func checkLocalRunner(in, raw json.RawMessage) (json.RawMessage, error) {
	var v localRunner
	if !decodeSetting(in, &v, true) {
		return nil, errors.New(`use the form {"docker_host": "tcp://host:2375"}`)
	}
	var err error
	v.DockerHost, err = keepDockerAddress(v.DockerHost, readStored[localRunner](raw).DockerHost)
	return mustJSON(v), err
}

func showDockerCollector(raw json.RawMessage) json.RawMessage {
	v := readStored[dockerCollector](raw)
	v.Host = secret.MaskServer(v.Host)
	return mustJSON(v)
}

func checkDockerCollector(in, raw json.RawMessage) (json.RawMessage, error) {
	var v dockerCollector
	if !decodeSetting(in, &v, false) {
		return nil, errors.New(`use the form {"enabled": true, "host": "tcp://host:2375", "interval_minutes": 5}`)
	}
	var err error
	v.Host, err = keepDockerAddress(v.Host, readStored[dockerCollector](raw).Host)
	return mustJSON(v), err
}

func showNtfy(raw json.RawMessage) json.RawMessage {
	v := readStored[notify.NtfyConfig](raw)
	v.URL = secret.MaskServer(v.URL)
	return mustJSON(v)
}

// checkNtfy never joins a stored password to a changed URL: ntfy receives
// the password.
func checkNtfy(in, raw json.RawMessage) (json.RawMessage, error) {
	var v notify.NtfyConfig
	if !decodeSetting(in, &v, false) {
		return nil, errors.New(`use the form {"url": "https://ntfy.example.net", "topic": "refloat"}`)
	}
	stored := readStored[notify.NtfyConfig](raw).URL
	switch {
	case v.URL == secret.MaskServer(stored):
		v.URL = stored
	case strings.Contains(v.URL, secret.Redacted):
		return nil, errors.New("the ntfy server URL changed while a part of it was hidden: enter the hidden part again, or remove it")
	case v.URL != "" && !validHTTPServer(v.URL):
		return nil, errors.New("the ntfy server URL is not valid: use the form https://ntfy.example.net, with a user or a password in it URL-encoded")
	}
	return mustJSON(v), nil
}

func validHTTPServer(addr string) bool {
	u, err := url.Parse(addr)
	return err == nil && len(addr) <= maxServerURL && secret.ClearServer(addr) &&
		(u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
}

// ntfyServerChanged reports whether a stored access token belongs to
// another server than the one in the new value.
func ntfyServerChanged(stored, value json.RawMessage) bool {
	from, to := readStored[notify.NtfyConfig](stored).URL, readStored[notify.NtfyConfig](value).URL
	if from == "" || from == to {
		return false
	}
	origin := notify.ServerOrigin(from)
	return origin == "" || origin != notify.ServerOrigin(to)
}
