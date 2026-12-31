// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kubereport

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// clusterConfigMap is created by Kubernetes in every namespace and mounted
// in every pod that has a service account token.
const clusterConfigMap = "kube-root-ca.crt"

// needs gathers what the workloads name. The keys of each map are names;
// workload names are "Kind/name".
type needs struct {
	claims     map[string]set // claim -> workloads
	secrets    map[string]*needed
	configMaps map[string]*needed
	literals   map[Literal]bool
	databases  map[string]*Database // workload -> database
	others     map[OtherVolume]bool
}

type set map[string]bool

func (s set) sorted() []string { return slices.Sorted(maps.Keys(s)) }

// needed is a Secret or ConfigMap and how the workloads use it.
type needed struct {
	keys, workloads set
	whole           bool // used without naming keys
}

func newNeeds() *needs {
	return &needs{
		claims:     map[string]set{},
		secrets:    map[string]*needed{},
		configMaps: map[string]*needed{},
		literals:   map[Literal]bool{},
		databases:  map[string]*Database{},
		others:     map[OtherVolume]bool{},
	}
}

func (n *needs) addClaim(claim, workload string) {
	if claim == "" {
		return
	}
	if n.claims[claim] == nil {
		n.claims[claim] = set{}
	}
	n.claims[claim][workload] = true
}

// addRef records a use of a Secret or ConfigMap; no keys means all of it.
func addRef(refs map[string]*needed, name, workload string, keys ...string) {
	if name == "" {
		return
	}
	ref := refs[name]
	if ref == nil {
		ref = &needed{keys: set{}, workloads: set{}}
		refs[name] = ref
	}
	ref.workloads[workload] = true
	ref.whole = ref.whole || len(keys) == 0
	for _, k := range keys {
		ref.keys[k] = true
	}
}

// addPod records what a pod, or the template of one, names.
func (n *needs) addPod(workload, podName string, spec podSpec) {
	for _, ref := range spec.ImagePullSecrets {
		addRef(n.secrets, ref.Name, workload)
	}
	for _, c := range slices.Concat(spec.InitContainers, spec.Containers, spec.EphemeralContainers) {
		n.addContainer(workload, c)
	}
	for _, v := range spec.Volumes {
		n.addVolume(workload, podName, v)
	}
}

func (n *needs) addContainer(workload string, c container) {
	for _, from := range c.EnvFrom {
		if from.SecretRef != nil {
			addRef(n.secrets, from.SecretRef.Name, workload)
		}
		if from.ConfigMapRef != nil {
			addRef(n.configMaps, from.ConfigMapRef.Name, workload)
		}
	}
	for _, env := range c.Env {
		if from := env.ValueFrom; from != nil {
			if from.SecretKeyRef != nil {
				addRef(n.secrets, from.SecretKeyRef.Name, workload, from.SecretKeyRef.Key)
			}
			if from.ConfigMapKeyRef != nil {
				addRef(n.configMaps, from.ConfigMapKeyRef.Name, workload, from.ConfigMapKeyRef.Key)
			}
		}
		if env.Secret {
			n.literals[Literal{Workload: workload, Container: c.Name, Where: "variable " + env.Name}] = true
		}
	}
	for _, where := range c.SecretIn {
		n.literals[Literal{Workload: workload, Container: c.Name, Where: where}] = true
	}
	if engine := databaseEngine(c.Image); engine != "" {
		n.databases[workload] = &Database{Workload: workload, Engine: engine}
	}
}

// addVolume records the source of one volume of a pod. Which one it is
// shows in the name of its only field beside "name".
func (n *needs) addVolume(workload, podName string, volume map[string]any) {
	name, _ := volume["name"].(string)
	for kind, value := range volume {
		if kind == "name" {
			continue
		}
		src, _ := value.(map[string]any)
		switch kind {
		case "persistentVolumeClaim":
			n.addClaim(text(src, "claimName"), workload)
		case "ephemeral":
			// The claim is named after the pod, so a template has none.
			if podName != "" {
				n.addClaim(podName+"-"+name, workload)
			}
		case "secret":
			addRef(n.secrets, text(src, "secretName"), workload, itemKeys(src)...)
		case "configMap":
			n.addConfigMap(src, workload)
		case "projected":
			for _, s := range list(src, "sources") {
				if sec, ok := s["secret"].(map[string]any); ok {
					addRef(n.secrets, text(sec, "name"), workload, itemKeys(sec)...)
				}
				if cm, ok := s["configMap"].(map[string]any); ok {
					n.addConfigMap(cm, workload)
				}
			}
		case "emptyDir", "downwardAPI", "image":
			// Nothing in these outlives the pod or comes from a backup.
		default:
			n.others[OtherVolume{Workload: workload, Volume: name, Type: kind}] = true
			for _, field := range []string{"secretRef", "nodePublishSecretRef"} {
				if ref, ok := src[field].(map[string]any); ok {
					addRef(n.secrets, text(ref, "name"), workload)
				}
			}
			addRef(n.secrets, text(src, "secretName"), workload)
		}
	}
}

func (n *needs) addConfigMap(src map[string]any, workload string) {
	if name := text(src, "name"); name != clusterConfigMap {
		addRef(n.configMaps, name, workload, itemKeys(src)...)
	}
}

func text(m map[string]any, field string) string {
	s, _ := m[field].(string)
	return s
}

func list(m map[string]any, field string) []map[string]any {
	var out []map[string]any
	items, _ := m[field].([]any)
	for _, item := range items {
		if entry, ok := item.(map[string]any); ok {
			out = append(out, entry)
		}
	}
	return out
}

// itemKeys returns the keys a volume picks; none means every key.
func itemKeys(src map[string]any) []string {
	var keys []string
	for _, item := range list(src, "items") {
		keys = append(keys, text(item, "key"))
	}
	return keys
}

// workloadOf names the workload a pod belongs to: its controller, or the
// Deployment behind a ReplicaSet, or the pod itself.
func workloadOf(pod podObject) string {
	for _, owner := range pod.Metadata.OwnerReferences {
		if !owner.Controller {
			continue
		}
		hash := pod.Metadata.Labels["pod-template-hash"]
		if name, ok := strings.CutSuffix(owner.Name, "-"+hash); ok && hash != "" && owner.Kind == "ReplicaSet" {
			return "Deployment/" + name
		}
		return owner.Kind + "/" + owner.Name
	}
	return "Pod/" + pod.Metadata.Name
}

// maxReplicas bounds the expected claims listed for one StatefulSet.
const maxReplicas = 1000

// addStatefulSet records the claims a StatefulSet made from its templates,
// named <template>-<set>-<ordinal>: those that exist, and those its
// replicas need. It reports whether all of the latter were listed.
func (n *needs) addStatefulSet(s controllerObject, claims []claimObject) bool {
	workload := "StatefulSet/" + s.Metadata.Name
	replicas := s.replicas()
	for _, t := range s.Spec.VolumeClaimTemplates {
		prefix := t.Metadata.Name + "-" + s.Metadata.Name + "-"
		re := regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `\d+$`)
		for _, c := range claims {
			if re.MatchString(c.Metadata.Name) {
				n.addClaim(c.Metadata.Name, workload)
			}
		}
		for i := range min(replicas, maxReplicas) {
			n.addClaim(prefix+strconv.Itoa(s.Spec.Ordinals.Start+i), workload)
		}
	}
	return replicas <= maxReplicas || len(s.Spec.VolumeClaimTemplates) == 0
}

// replicas is how many pods the controller should have; 1 when not set.
func (s controllerObject) replicas() int {
	if s.Spec.Replicas == nil {
		return 1
	}
	return *s.Spec.Replicas
}

// databaseImages maps a part of an image name to the server it runs.
var databaseImages = []struct{ part, engine string }{
	{"postgres", "PostgreSQL"}, {"postgis", "PostgreSQL"}, {"pgvector", "PostgreSQL"}, {"timescale", "PostgreSQL"},
	{"mariadb", "MariaDB"}, {"mysql", "MySQL"}, {"percona", "Percona"},
	{"mongo", "MongoDB"}, {"cockroach", "CockroachDB"}, {"influxdb", "InfluxDB"}, {"clickhouse", "ClickHouse"},
}

// databaseEngine recognises a database server by its image name, "" for
// any other image.
func databaseEngine(image string) string {
	image, _, _ = strings.Cut(image, "@")
	base, _, _ := strings.Cut(path.Base(image), ":")
	for _, tool := range []string{"exporter", "operator", "express", "backup"} {
		if strings.Contains(base, tool) {
			return ""
		}
	}
	for _, d := range databaseImages {
		if strings.Contains(base, d.part) {
			return d.engine
		}
	}
	return ""
}
