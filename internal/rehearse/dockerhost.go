// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/secret"
)

// dockerEndpoint is how one side of the rehearsal reaches its engine.
type dockerEndpoint struct {
	host    string // "" = what the Docker client reads from the environment
	certDir string // ca.pem, cert.pem and key.pem of a TLS connection; "" = no TLS
}

// dockerEndpoint resolves a --source-host or --drill-host value and the
// Docker TLS variables. The variables apply to tcp:// hosts only.
// DOCKER_TLS_VERIFY turns TLS on with any non-empty value, "0" included,
// as in the docker CLI, and the server is always verified: DOCKER_TLS
// alone, which the CLI takes as TLS without verification, is an error.
func (o Options) dockerEndpoint(host string) (dockerEndpoint, error) {
	resolved := cmp.Or(host, lookupEnv(o.Env, "DOCKER_HOST"), client.DefaultDockerHost)
	verify := lookupEnv(o.Env, "DOCKER_TLS_VERIFY") != ""
	certDir := lookupEnv(o.Env, "DOCKER_CERT_PATH")
	if !strings.HasPrefix(resolved, "tcp://") {
		if certDir != "" {
			// Without an explicit host the Docker client would speak TLS to the socket.
			return dockerEndpoint{host: resolved}, nil
		}
		return dockerEndpoint{host: host}, nil
	}
	if !verify {
		for _, name := range []string{"DOCKER_TLS", "DOCKER_CERT_PATH"} {
			if lookupEnv(o.Env, name) != "" {
				return dockerEndpoint{}, fmt.Errorf("%[1]s is set without DOCKER_TLS_VERIFY: "+
					"set DOCKER_TLS_VERIFY=1 to use TLS with %[2]s, or unset %[1]s to connect without TLS", name, secret.MaskServer(resolved))
			}
		}
		return dockerEndpoint{host: host}, nil
	}
	if certDir == "" {
		certDir = lookupEnv(o.Env, "DOCKER_CONFIG")
	}
	if home := lookupEnv(o.Env, "HOME"); certDir == "" && home != "" {
		certDir = filepath.Join(home, ".docker")
	}
	if certDir == "" {
		return dockerEndpoint{}, errors.New("DOCKER_TLS_VERIFY is set without DOCKER_CERT_PATH: " +
			"set it to the directory holding ca.pem, cert.pem and key.pem")
	}
	return dockerEndpoint{host: resolved, certDir: certDir}, nil
}

// checkCerts loads the endpoint's TLS files without connecting.
func (e dockerEndpoint) checkCerts() error {
	if e.certDir == "" {
		return nil
	}
	runner, err := drill.NewDockerRunnerTLS(e.host, e.certDir)
	if err != nil {
		return fmt.Errorf("DOCKER_TLS_VERIFY is set, and %s needs ca.pem, cert.pem and key.pem in %s: %w", secret.MaskServer(e.host), e.certDir, err)
	}
	return runner.Close()
}
