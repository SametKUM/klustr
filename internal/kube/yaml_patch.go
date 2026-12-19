package kube

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func decodeResourceYAML(body string) (*unstructured.Unstructured, error) {
	data, err := yaml.YAMLToJSON([]byte(body))
	if err != nil {
		return nil, err
	}
	// Unstructured preserves int64 values that a generic JSON decode rounds.
	obj := &unstructured.Unstructured{}
	if err := obj.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	return obj, nil
}

var escapePointerToken = strings.NewReplacer("~", "~0", "/", "~1")

// JSON Patch distinguishes explicit nulls in nullable CRD fields from removals.
type yamlPatch []map[string]any

func resourceYAMLPatch(shown, edited *unstructured.Unstructured) ([]byte, error) {
	ops := yamlPatch{}
	ops.diff("", shown.Object, edited.Object)
	return json.Marshal(ops)
}

func (ops *yamlPatch) diff(path string, before, after map[string]any) {
	for _, key := range slices.Sorted(maps.Keys(before)) {
		if _, ok := after[key]; !ok {
			*ops = append(*ops, map[string]any{"op": "remove", "path": path + "/" + escapePointerToken.Replace(key)})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(after)) {
		old, exists := before[key]
		value := after[key]
		if exists && reflect.DeepEqual(old, value) {
			continue
		}
		child := path + "/" + escapePointerToken.Replace(key)
		oldMap, wasMap := old.(map[string]any)
		newMap, isMap := value.(map[string]any)
		if wasMap && isMap {
			ops.diff(child, oldMap, newMap)
			continue
		}
		op := "add"
		if exists {
			op = "replace"
		}
		*ops = append(*ops, map[string]any{"op": op, "path": child, "value": value})
	}
}
