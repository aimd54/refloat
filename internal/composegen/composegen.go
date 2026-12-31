// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package composegen reconstructs a runnable Compose definition for a
// service purely from observed graph state: drill L0 proves the
// runtime definition survives in Refloat's data alone, and the runbook
// embeds the same output (G2: the printed procedure IS the tested one).
package composegen

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
	"gopkg.in/yaml.v3"
)

type Result struct {
	ComposeYAML []byte   `json:"compose_yaml"`
	EnvTemplate []byte   `json:"env_template"`
	Notes       []string `json:"notes,omitempty"`
}

type containerAttrs struct {
	Name            string            `json:"name"`
	Image           string            `json:"image"`
	RepoDigest      string            `json:"repo_digest"`
	RestartPolicy   string            `json:"restart_policy"`
	Env             []string          `json:"env"`
	Labels          map[string]string `json:"labels"`
	ComposeProject  string            `json:"compose_project"`
	ComposeService  string            `json:"compose_service"`
	Entrypoint      []string          `json:"entrypoint"`
	Cmd             []string          `json:"cmd"`
	User            string            `json:"user"`
	HasHealthcheck  bool              `json:"has_healthcheck"`
	HealthcheckTest string            `json:"healthcheck_test"`
	Mounts          []struct {
		Type        string `json:"type"`
		Name        string `json:"name"`
		Source      string `json:"source"`
		Destination string `json:"destination"`
		RW          bool   `json:"rw"`
	} `json:"mounts"`
	Ports []struct {
		Proto         string `json:"proto"`
		ContainerPort int    `json:"container_port"`
		HostIP        string `json:"host_ip"`
		HostPort      int    `json:"host_port"`
		Random        bool   `json:"random"`
	} `json:"ports"`
}

// Generate builds the compose document for a service from its member
// containers' observed attributes and dependency edges.
func Generate(st *store.Store, serviceID string) (*Result, error) {
	svc, err := st.ServiceByID(serviceID)
	if err != nil {
		return nil, err
	}
	if svc == nil {
		return nil, fmt.Errorf("service %s not found", serviceID)
	}
	members, err := st.ServiceMembers(serviceID)
	if err != nil {
		return nil, err
	}

	res := &Result{}
	var envTemplate []string
	services := map[string]map[string]any{}
	volumes := map[string]bool{}
	networksTop := map[string]bool{}
	idToSvcName := map[string]string{}

	var memberIDs []string
	for _, m := range members {
		if m.Kind != "Container" || m.DeletedAt != nil {
			continue
		}
		memberIDs = append(memberIDs, m.ID)
		var attrs containerAttrs
		if err := json.Unmarshal(m.Attrs, &attrs); err != nil {
			res.Notes = append(res.Notes, fmt.Sprintf("container %s: attrs unreadable, skipped", m.NaturalKey))
			continue
		}
		name := attrs.ComposeService
		if name == "" {
			name = attrs.Name
		}
		if name == "" {
			continue
		}
		idToSvcName[m.ID] = name

		entry := map[string]any{}
		switch {
		case attrs.RepoDigest != "":
			entry["image"] = attrs.RepoDigest
		case attrs.Image != "":
			entry["image"] = attrs.Image
			res.Notes = append(res.Notes, fmt.Sprintf("%s: no digest observed; image pinned by tag only", name))
		default:
			res.Notes = append(res.Notes, fmt.Sprintf("%s: no image reference observed", name))
		}

		if attrs.RestartPolicy != "" && attrs.RestartPolicy != "no" {
			entry["restart"] = attrs.RestartPolicy
		}

		// Only recorded when they differ from the image defaults: an
		// override is part of the runtime definition being preserved.
		if len(attrs.Entrypoint) > 0 {
			entry["entrypoint"] = attrs.Entrypoint
		}
		if len(attrs.Cmd) > 0 {
			entry["command"] = attrs.Cmd
		}
		if attrs.User != "" {
			entry["user"] = attrs.User
		}

		var envList []string
		for _, kv := range attrs.Env {
			k, v, _ := strings.Cut(kv, "=")
			if k == "PATH" || k == "HOME" {
				continue // image-provided noise
			}
			if v == "" || strings.Contains(v, secret.Redacted) {
				envList = append(envList, fmt.Sprintf("%s=${%s}", k, k))
				envTemplate = append(envTemplate, k+"=")
			} else {
				envList = append(envList, kv)
				if secret.IsSecretFileVar(k) {
					res.Notes = append(res.Notes, fmt.Sprintf("%s: %s reads a secret from the file %s, whose content is never stored by refloat", name, k, v))
				}
			}
		}
		sort.Strings(envList)
		if len(envList) > 0 {
			entry["environment"] = envList
		}

		var mountList []string
		for _, mnt := range attrs.Mounts {
			mode := "rw"
			if !mnt.RW {
				mode = "ro"
			}
			switch mnt.Type {
			case "volume":
				if mnt.Name != "" {
					mountList = append(mountList, fmt.Sprintf("%s:%s:%s", mnt.Name, mnt.Destination, mode))
					volumes[mnt.Name] = true
				}
			case "bind":
				mountList = append(mountList, fmt.Sprintf("%s:%s:%s", mnt.Source, mnt.Destination, mode))
			}
		}
		sort.Strings(mountList)
		if len(mountList) > 0 {
			entry["volumes"] = mountList
		}

		// The engine reports one binding per address family (0.0.0.0
		// and ::); collapse them into one compose entry.
		portSet := map[string]bool{}
		var portList []string
		for _, p := range attrs.Ports {
			if p.HostPort == 0 && !p.Random {
				continue
			}
			entry := fmt.Sprintf("%d:%d/%s", p.HostPort, p.ContainerPort, p.Proto)
			if p.Random {
				entry = fmt.Sprintf("%d/%s", p.ContainerPort, p.Proto)
			}
			if !portSet[entry] {
				portSet[entry] = true
				portList = append(portList, entry)
			}
		}
		sort.Strings(portList)
		if len(portList) > 0 {
			entry["ports"] = portList
		}

		if attrs.HasHealthcheck && strings.HasPrefix(attrs.HealthcheckTest, "CMD-SHELL ") {
			entry["healthcheck"] = map[string]any{
				"test": []string{"CMD-SHELL", strings.TrimPrefix(attrs.HealthcheckTest, "CMD-SHELL ")},
			}
		} else if attrs.HasHealthcheck {
			res.Notes = append(res.Notes, fmt.Sprintf("%s: image defines a healthcheck (not reconstructable from observation)", name))
		}

		services[name] = entry
	}

	if len(services) == 0 {
		return nil, fmt.Errorf("service %s has no live containers to reconstruct", svc.Name)
	}

	// depends_on from observed compose labels between member containers.
	for _, id := range memberIDs {
		edges, err := st.ListEdges(store.EdgeFilter{EntityID: id})
		if err != nil {
			return nil, err
		}
		src := idToSvcName[id]
		for _, e := range edges {
			if e.Kind != "DEPENDS_ON" || e.RuleID != "docker.compose.depends_on" || e.Src != id {
				continue
			}
			dst, ok := idToSvcName[e.Dst]
			if !ok || src == "" {
				continue
			}
			deps, _ := services[src]["depends_on"].([]string)
			deps = append(deps, dst)
			sort.Strings(deps)
			services[src]["depends_on"] = deps
		}
		for _, e := range edges {
			if e.Kind == "ATTACHED_TO" && e.Src == id {
				if net, err := st.EntityByID(e.Dst); err == nil && net != nil && net.Kind == "Network" {
					parts := strings.Split(net.NaturalKey, "/network/")
					if len(parts) == 2 && parts[1] != "bridge" && parts[1] != "host" && parts[1] != "none" {
						networksTop[parts[1]] = true
					}
				}
			}
		}
	}

	doc := map[string]any{"name": svc.Name, "services": services}
	if len(volumes) > 0 {
		vols := map[string]any{}
		for v := range volumes {
			vols[v] = nil
		}
		doc["volumes"] = vols
	}
	if len(networksTop) > 0 {
		nets := map[string]any{}
		for n := range networksTop {
			nets[n] = nil
		}
		doc["networks"] = nets
	}

	var buf strings.Builder
	buf.WriteString("# Generated by refloat from observed state: drill L0 artifact.\n")
	fmt.Fprintf(&buf, "# Service: %s\n", svc.Name)
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil { // Close flushes; skipping the check could truncate the artifact
		return nil, err
	}
	res.ComposeYAML = []byte(buf.String())

	sort.Strings(envTemplate)
	envTemplate = dedupe(envTemplate)
	if len(envTemplate) > 0 {
		res.EnvTemplate = []byte("# Fill these from your password manager; values are never stored by refloat.\n" +
			strings.Join(envTemplate, "\n") + "\n")
	}
	sort.Strings(res.Notes)
	return res, nil
}

func dedupe(in []string) []string {
	var out []string
	for i, v := range in {
		if i == 0 || v != in[i-1] {
			out = append(out, v)
		}
	}
	return out
}
