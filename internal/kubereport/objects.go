// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kubereport

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/kube"
	"github.com/aimd54/refloat/internal/secret"
)

// The resources of the Kubernetes API the report reads. A backup source
// adds its own. Secrets and ConfigMaps are never read.
var (
	claimsResource       = kube.Resource{Version: "v1", Plural: "persistentvolumeclaims"}
	podsResource         = kube.Resource{Version: "v1", Plural: "pods"}
	volumesResource      = kube.Resource{Version: "v1", Plural: "persistentvolumes"}
	deploymentsResource  = kube.Resource{Group: "apps", Version: "v1", Plural: "deployments"}
	statefulSetsResource = kube.Resource{Group: "apps", Version: "v1", Plural: "statefulsets"}
)

// The types below hold the fields the report uses, under the names the
// API gives them.

type objectMeta struct {
	Name              string            `json:"name"`
	UID               string            `json:"uid"`
	CreationTimestamp *time.Time        `json:"creationTimestamp"`
	Labels            map[string]string `json:"labels"`
	DeletionTimestamp *time.Time        `json:"deletionTimestamp"`
	OwnerReferences   []struct {
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		Controller bool   `json:"controller"`
	} `json:"ownerReferences"`
}

type claimObject struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		VolumeName string `json:"volumeName"`
	} `json:"spec"`
}

// PersistentVolume is what a backup source needs to know of a volume.
type PersistentVolume struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		ClaimRef *struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
			UID       string `json:"uid"`
		} `json:"claimRef"`
		CSI *struct {
			Driver       string `json:"driver"`
			VolumeHandle string `json:"volumeHandle"`
		} `json:"csi"`
	} `json:"spec"`
}

type podObject struct {
	Metadata objectMeta `json:"metadata"`
	Spec     podSpec    `json:"spec"`
}

// controllerObject is a Deployment or a StatefulSet.
type controllerObject struct {
	Metadata objectMeta `json:"metadata"`
	Spec     struct {
		// Replicas and Ordinals say which claims a StatefulSet expects.
		Replicas *int `json:"replicas"`
		Ordinals struct {
			Start int `json:"start"`
		} `json:"ordinals"`
		Template struct {
			Spec podSpec `json:"spec"`
		} `json:"template"`
		VolumeClaimTemplates []struct {
			Metadata objectMeta `json:"metadata"`
		} `json:"volumeClaimTemplates"`
	} `json:"spec"`
}

type nameRef struct {
	Name string `json:"name"`
}

type podSpec struct {
	Containers          []container      `json:"containers"`
	InitContainers      []container      `json:"initContainers"`
	EphemeralContainers []container      `json:"ephemeralContainers"`
	ImagePullSecrets    []nameRef        `json:"imagePullSecrets"`
	Volumes             []map[string]any `json:"volumes"`
}

type keyRef struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

type envVar struct {
	Name      string `json:"name"`
	Value     string `json:"value"` // empty once decoded, see container
	ValueFrom *struct {
		SecretKeyRef    *keyRef `json:"secretKeyRef"`
		ConfigMapKeyRef *keyRef `json:"configMapKeyRef"`
	} `json:"valueFrom"`

	// Secret reports that the value looked like a secret.
	Secret bool `json:"-"`
}

// container is a container of a pod. Decoding it notes where a secret is
// written in its environment, commands, probes or hooks, and keeps no value.
type container struct {
	Name    string `json:"name"`
	Image   string `json:"image"`
	EnvFrom []struct {
		SecretRef    *nameRef `json:"secretRef"`
		ConfigMapRef *nameRef `json:"configMapRef"`
	} `json:"envFrom"`
	Env []envVar `json:"env"`

	// SecretIn names the other fields that hold what looks like a secret.
	SecretIn []string `json:"-"`
}

// action is what a probe or a lifecycle hook does.
type action struct {
	Exec *struct {
		Command []string `json:"command"`
	} `json:"exec"`
	HTTPGet *struct {
		Path        string `json:"path"`
		HTTPHeaders []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"httpHeaders"`
	} `json:"httpGet"`
}

// secretIn names the fields of a that hold what looks like a secret.
func (a *action) secretIn(name string) []string {
	var out []string
	if a == nil {
		return nil
	}
	if a.Exec != nil && textHoldsSecret(strings.Join(a.Exec.Command, " ")) {
		out = append(out, name+" command")
	}
	if a.HTTPGet != nil {
		if textHoldsSecret(a.HTTPGet.Path) {
			out = append(out, name+" path")
		}
		for _, h := range a.HTTPGet.HTTPHeaders {
			if holdsSecret(h.Name, h.Value) || (strings.EqualFold(h.Name, "cookie") && h.Value != "") {
				out = append(out, name+" header "+h.Name)
			}
		}
	}
	return out
}

func (c *container) UnmarshalJSON(data []byte) error {
	type plain container
	raw := struct {
		*plain
		Command        []string `json:"command"`
		Args           []string `json:"args"`
		LivenessProbe  *action  `json:"livenessProbe"`
		ReadinessProbe *action  `json:"readinessProbe"`
		StartupProbe   *action  `json:"startupProbe"`
		Lifecycle      struct {
			PostStart *action `json:"postStart"`
			PreStop   *action `json:"preStop"`
		} `json:"lifecycle"`
	}{plain: (*plain)(c)}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for i := range c.Env {
		c.Env[i].Secret = holdsSecret(c.Env[i].Name, c.Env[i].Value)
		c.Env[i].Value = ""
	}
	if textHoldsSecret(strings.Join(append(raw.Command, raw.Args...), " ")) {
		c.SecretIn = append(c.SecretIn, "command")
	}
	c.SecretIn = slices.Concat(c.SecretIn,
		raw.LivenessProbe.secretIn("livenessProbe"), raw.ReadinessProbe.secretIn("readinessProbe"),
		raw.StartupProbe.secretIn("startupProbe"),
		raw.Lifecycle.PostStart.secretIn("postStart"), raw.Lifecycle.PreStop.secretIn("preStop"))
	return nil
}

// referenceRe matches $(NAME), which Kubernetes replaces with the value of
// another variable of the container.
var referenceRe = regexp.MustCompile(`\$\([A-Za-z_][A-Za-z0-9_.-]*\)`)

func withoutReferences(text string) string { return referenceRe.ReplaceAllString(text, "") }

func textHoldsSecret(text string) bool {
	text = withoutReferences(text)
	return secret.SanitizeText(text) != text
}

// holdsSecret reports whether a variable's value looks like a secret or
// carries one. A reference to another variable and the path of a secret
// file are not secrets.
func holdsSecret(name, value string) bool {
	value = withoutReferences(value)
	if strings.HasSuffix(strings.ToUpper(name), "_FILE") && strings.HasPrefix(value, "/") {
		return false
	}
	return secret.RedactEnvValue(name, value) != value || secret.SanitizeText(value) != value
}
