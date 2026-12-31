// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"strings"
	"testing"
)

func TestDockerEndpoint(t *testing.T) {
	const tcp, sock = "tcp://newbox.example:2376", "unix:///tmp/newbox.sock"
	cases := []struct {
		name, host string
		env        []string
		want       dockerEndpoint
		wantErr    string
	}{
		{"nothing set", "", nil, dockerEndpoint{}, ""},
		{"tcp without TLS variables", tcp, nil, dockerEndpoint{host: tcp}, ""},
		{"empty variables count as unset", tcp, []string{"DOCKER_TLS_VERIFY=", "DOCKER_CERT_PATH="}, dockerEndpoint{host: tcp}, ""},
		{"verify and path", tcp, []string{"DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/certs"}, dockerEndpoint{tcp, "/certs"}, ""},
		{"verify=0 verifies too", tcp, []string{"DOCKER_TLS_VERIFY=0", "DOCKER_CERT_PATH=/certs"}, dockerEndpoint{tcp, "/certs"}, ""},
		{"host from DOCKER_HOST", "", []string{"DOCKER_HOST=" + tcp, "DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/certs"}, dockerEndpoint{tcp, "/certs"}, ""},
		{"flag wins over DOCKER_HOST", sock, []string{"DOCKER_HOST=" + tcp, "DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/certs"}, dockerEndpoint{host: sock}, ""},
		{"default directory", tcp, []string{"DOCKER_TLS_VERIFY=1", "HOME=/home/you"}, dockerEndpoint{tcp, "/home/you/.docker"}, ""},
		{"DOCKER_CONFIG directory", tcp, []string{"DOCKER_TLS_VERIFY=1", "HOME=/home/you", "DOCKER_CONFIG=/cfg"}, dockerEndpoint{tcp, "/cfg"}, ""},
		{"no directory at all", tcp, []string{"DOCKER_TLS_VERIFY=1"}, dockerEndpoint{}, "DOCKER_TLS_VERIFY is set without DOCKER_CERT_PATH"},
		{"path without verify", tcp, []string{"DOCKER_CERT_PATH=/certs"}, dockerEndpoint{}, "DOCKER_CERT_PATH is set without DOCKER_TLS_VERIFY"},
		{"path, verify empty", tcp, []string{"DOCKER_CERT_PATH=/certs", "DOCKER_TLS_VERIFY="}, dockerEndpoint{}, "DOCKER_CERT_PATH is set without DOCKER_TLS_VERIFY"},
		{"DOCKER_TLS without verify", tcp, []string{"DOCKER_TLS=1"}, dockerEndpoint{}, "DOCKER_TLS is set without DOCKER_TLS_VERIFY"},
		{"password in the host", "tcp://bob:hunter2@h:1", []string{"DOCKER_TLS=1"}, dockerEndpoint{}, "to use TLS with tcp://bob:[REDACTED]@h:1,"},
		{"DOCKER_TLS=0 without verify", tcp, []string{"DOCKER_TLS=0", "DOCKER_CERT_PATH=/certs"}, dockerEndpoint{}, "DOCKER_TLS is set without DOCKER_TLS_VERIFY"},
		{"DOCKER_TLS empty", tcp, []string{"DOCKER_TLS="}, dockerEndpoint{host: tcp}, ""},
		{"DOCKER_TLS with verify", tcp, []string{"DOCKER_TLS=1", "DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/certs"}, dockerEndpoint{tcp, "/certs"}, ""},
		{"unix socket ignores DOCKER_TLS", sock, []string{"DOCKER_TLS=1"}, dockerEndpoint{host: sock}, ""},
		{"unix socket ignores them", sock, []string{"DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/certs"}, dockerEndpoint{host: sock}, ""},
		{"default socket is named", "", []string{"DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/certs"}, dockerEndpoint{host: "unix:///var/run/docker.sock"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Options{Env: c.env}.dockerEndpoint(c.host)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v; want it to contain %q", err, c.wantErr)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("dockerEndpoint(%q) = %+v, %v; want %+v", c.host, got, err, c.want)
			}
		})
	}
}
