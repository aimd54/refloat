// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package kube reads objects from a Kubernetes API server. It has two
// operations, get and list, and no way to send any other request.
package kube

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// serviceAccountDir is where a pod finds its own credentials.
const serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// Config says how to reach one API server and as whom.
type Config struct {
	Server   string
	ProxyURL string
	Token    string
	TLS      *tls.Config
	// Warnings say what is weak about the connection, for the user to see.
	Warnings []string
	// Unverified is set when nothing proves which server answers.
	Unverified bool
}

// kubeconfig is the part of a kubeconfig file this package reads. The
// fields it refuses are decoded too, so they are never silently ignored.
type kubeconfig struct {
	CurrentContext string `yaml:"current-context"`
	Clusters       []struct {
		Name    string  `yaml:"name"`
		Cluster cluster `yaml:"cluster"`
	} `yaml:"clusters"`
	Users []struct {
		Name string `yaml:"name"`
		User user   `yaml:"user"`
	} `yaml:"users"`
	Contexts []struct {
		Name    string `yaml:"name"`
		Context struct {
			Cluster string `yaml:"cluster"`
			User    string `yaml:"user"`
		} `yaml:"context"`
	} `yaml:"contexts"`
}

type cluster struct {
	Server        string `yaml:"server"`
	CAFile        string `yaml:"certificate-authority"`
	CAData        string `yaml:"certificate-authority-data"`
	Insecure      bool   `yaml:"insecure-skip-tls-verify"`
	TLSServerName string `yaml:"tls-server-name"`
	ProxyURL      string `yaml:"proxy-url"`
}

type user struct {
	CertFile     string    `yaml:"client-certificate"`
	CertData     string    `yaml:"client-certificate-data"`
	KeyFile      string    `yaml:"client-key"`
	KeyData      string    `yaml:"client-key-data"`
	Token        string    `yaml:"token"`
	TokenFile    string    `yaml:"tokenFile"`
	Username     string    `yaml:"username"`
	Password     string    `yaml:"password"`
	Exec         yaml.Node `yaml:"exec"`
	AuthProvider yaml.Node `yaml:"auth-provider"`
	As           string    `yaml:"as"`
	AsUID        string    `yaml:"as-uid"`
	AsGroups     []string  `yaml:"as-groups"`
	AsExtra      yaml.Node `yaml:"as-user-extra"`
}

// unsupported names the first setting of u this package cannot honour.
func (u user) unsupported() string {
	switch {
	case !u.Exec.IsZero():
		return "a credential plugin (exec)"
	case !u.AuthProvider.IsZero():
		return "an auth provider (auth-provider)"
	case u.Username != "" || u.Password != "":
		return "a username and password"
	case u.As != "" || u.AsUID != "" || len(u.AsGroups) > 0 || !u.AsExtra.IsZero():
		return "impersonation (as)"
	}
	return ""
}

// Load finds the credentials: the file given, then $KUBECONFIG, then
// ~/.kube/config, then the service account of the pod it runs in.
// contextName selects a context; empty means the file's current one.
func Load(file, contextName string, getenv func(string) string) (Config, error) {
	if file == "" {
		file = getenv("KUBECONFIG")
		if len(filepath.SplitList(file)) > 1 {
			return Config{}, errors.New("KUBECONFIG lists several files, which are not merged: name one with --kubeconfig")
		}
	}
	if file == "" {
		if home := getenv("HOME"); home != "" {
			def := filepath.Join(home, ".kube", "config")
			if _, err := os.Stat(def); err == nil {
				file = def
			}
		}
	}
	if file != "" {
		return fromFile(file, contextName)
	}
	host, port := getenv("KUBERNETES_SERVICE_HOST"), getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return Config{}, errors.New("no kubeconfig found and not running in a pod: give --kubeconfig")
	}
	if contextName != "" {
		return Config{}, errors.New("--context needs a kubeconfig file, and none was found")
	}
	return inCluster(net.JoinHostPort(host, port), serviceAccountDir)
}

func inCluster(address, dir string) (Config, error) {
	cfg, err := cluster{Server: "https://" + address, CAFile: filepath.Join(dir, "ca.crt")}.
		config(user{TokenFile: filepath.Join(dir, "token")}, dir)
	if err != nil {
		return Config{}, fmt.Errorf("service account in %s: %w", dir, err)
	}
	return cfg, nil
}

func fromFile(file, contextName string) (Config, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return Config{}, fmt.Errorf("read kubeconfig: %w", err)
	}
	var kc kubeconfig
	if err := yaml.Unmarshal(data, &kc); err != nil {
		// The YAML error can quote the file, which holds credentials.
		return Config{}, fmt.Errorf("kubeconfig %s is not valid", file)
	}
	if contextName == "" {
		contextName = kc.CurrentContext
	}
	if contextName == "" {
		return Config{}, fmt.Errorf("kubeconfig %s has no current context: give --context", file)
	}
	clusterName, userName, found := "", "", false
	for _, c := range kc.Contexts {
		if c.Name == contextName {
			clusterName, userName, found = c.Context.Cluster, c.Context.User, true
			break
		}
	}
	if !found {
		return Config{}, fmt.Errorf("kubeconfig %s has no context %q", file, contextName)
	}
	var cl *cluster
	for i := range kc.Clusters {
		if kc.Clusters[i].Name == clusterName {
			cl = &kc.Clusters[i].Cluster
			break
		}
	}
	if cl == nil {
		return Config{}, fmt.Errorf("kubeconfig %s has no cluster %q", file, clusterName)
	}
	var us *user
	for i := range kc.Users {
		if kc.Users[i].Name == userName {
			us = &kc.Users[i].User
			break
		}
	}
	if us == nil {
		return Config{}, fmt.Errorf("kubeconfig %s has no user %q", file, userName)
	}
	if what := us.unsupported(); what != "" {
		return Config{}, fmt.Errorf("user %q of kubeconfig %s uses %s, which is not supported: use a token or a client certificate", userName, file, what)
	}
	return cl.config(*us, filepath.Dir(file))
}

// config resolves files relative to dir and builds the TLS settings.
func (c cluster) config(u user, dir string) (Config, error) {
	server, err := url.Parse(c.Server)
	switch {
	case err != nil || server.Host == "" || (server.Scheme != "https" && server.Scheme != "http"):
		return Config{}, errors.New("the cluster's server is not an http or https address")
	case server.User != nil:
		return Config{}, errors.New("the cluster's server holds a user name or password, which is not supported")
	case strings.ContainsAny(c.Server, "?#"):
		return Config{}, errors.New("the cluster's server holds a query or a fragment, which is not supported")
	case c.Insecure && (c.CAData != "" || c.CAFile != ""):
		return Config{}, errors.New("the cluster has both a certificate authority and insecure-skip-tls-verify: remove one")
	}
	cfg := Config{
		Server:   strings.TrimRight(c.Server, "/"),
		ProxyURL: c.ProxyURL,
		TLS: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			ServerName:         c.TLSServerName,
			InsecureSkipVerify: c.Insecure, //nolint:gosec // the kubeconfig asks for it
		},
	}

	ca, err := dataOrFile(c.CAData, c.CAFile, dir, "certificate-authority")
	if err != nil {
		return Config{}, err
	}
	if len(ca) > 0 {
		cfg.TLS.RootCAs = x509.NewCertPool()
		if !cfg.TLS.RootCAs.AppendCertsFromPEM(ca) {
			return Config{}, errors.New("certificate-authority holds no PEM certificate")
		}
	}

	cert, err := dataOrFile(u.CertData, u.CertFile, dir, "client-certificate")
	if err != nil {
		return Config{}, err
	}
	key, err := dataOrFile(u.KeyData, u.KeyFile, dir, "client-key")
	if err != nil {
		return Config{}, err
	}
	if len(cert) > 0 || len(key) > 0 {
		pair, err := tls.X509KeyPair(cert, key)
		if err != nil {
			return Config{}, fmt.Errorf("client certificate: %w", err)
		}
		cfg.TLS.Certificates = []tls.Certificate{pair}
	}

	// A token file wins over a token, as in kubectl.
	cfg.Token = u.Token
	if u.TokenFile != "" {
		token, err := os.ReadFile(resolve(u.TokenFile, dir))
		if err != nil {
			return Config{}, fileError("tokenFile", err)
		}
		cfg.Token = strings.TrimSpace(string(token))
		if cfg.Token == "" {
			return Config{}, errors.New("tokenFile is empty")
		}
	}
	if cfg.Token != "" && server.Scheme != "https" {
		return Config{}, errors.New("the cluster's server uses http: a token is only sent over https")
	}
	if server.Scheme == "http" {
		cfg.Unverified = true
		cfg.Warnings = append(cfg.Warnings, "the connection uses http: the server was not verified, and its answers could come from anyone on the way")
	}
	if c.Insecure {
		cfg.Unverified = true
		cfg.Warnings = append(cfg.Warnings, "the server's certificate was not verified (insecure-skip-tls-verify): its answers could come from anyone on the way")
	}
	if cfg.Token == "" && len(cfg.TLS.Certificates) == 0 {
		cfg.Warnings = append(cfg.Warnings, "no credentials were found for this user: the requests are anonymous")
	}
	return cfg, nil
}

// fileError says why the file of a field could not be read. It leaves the
// path out, since a credential is sometimes pasted in its place.
func fileError(field string, err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return fmt.Errorf("read %s: %w", field, err)
}

// dataOrFile returns inline base64 data, or the file's content. Inline
// data wins, as in kubectl.
func dataOrFile(data, file, dir, field string) ([]byte, error) {
	if data != "" {
		out, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			return nil, fmt.Errorf("%s-data is not base64", field)
		}
		return out, nil
	}
	if file == "" {
		return nil, nil
	}
	out, err := os.ReadFile(resolve(file, dir))
	if err != nil {
		return nil, fileError(field, err)
	}
	return out, nil
}

func resolve(file, dir string) string {
	if filepath.IsAbs(file) {
		return file
	}
	return filepath.Join(dir, file)
}
