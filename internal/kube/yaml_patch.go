package kube

import (
	"encoding/json"
	"fmt"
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

func resourceYAMLPatch(shown, edited, live *unstructured.Unstructured) ([]byte, error) {
	// Check the version in the same request as the writes to close the race
	// between fetching the live object and patching it.
	ops := yamlPatch{{"op": "test", "path": "/metadata/resourceVersion", "value": live.GetResourceVersion()}}
	if err := ops.diff("", shown.Object, edited.Object, live.Object); err != nil {
		return nil, err
	}
	return json.Marshal(ops)
}

// Merge independent map edits. Lists have no universal identity key across
// built-ins and CRDs, so replacing a concurrently changed list is a conflict.
func (ops *yamlPatch) diff(path string, before, after, live map[string]any) error {
	keys := maps.Clone(after)
	maps.Copy(keys, before)
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		old, had := before[key]
		value, want := after[key]
		if had == want && reflect.DeepEqual(old, value) {
			continue
		}
		current, exists := live[key]
		if exists == want && reflect.DeepEqual(current, value) {
			continue
		}

		child := path + "/" + escapePointerToken.Replace(key)
		oldMap, wasMap := old.(map[string]any)
		newMap, isMap := value.(map[string]any)
		liveMap, stillMap := current.(map[string]any)
		if (wasMap || !had) && isMap && stillMap {
			if err := ops.diff(child, oldMap, newMap, liveMap); err != nil {
				return err
			}
			continue
		}
		if had != exists || !reflect.DeepEqual(old, current) {
			return fmt.Errorf("resource changed at %s, refresh the YAML before editing", child)
		}
		switch {
		case !want:
			*ops = append(*ops, map[string]any{"op": "remove", "path": child})
		case !had:
			*ops = append(*ops, map[string]any{"op": "add", "path": child, "value": value})
		default:
			*ops = append(*ops, map[string]any{"op": "replace", "path": child, "value": value})
		}
	}
	return nil
}
