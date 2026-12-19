package kube

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kubejson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"
)

func decodeResourceYAML(body string) (*unstructured.Unstructured, error) {
	// Wails logs binding errors. Decoder errors (including the missing-kind
	// error from Unstructured.UnmarshalJSON) can quote the entire Secret.
	data, err := yaml.YAMLToJSON([]byte(body))
	if err != nil {
		return nil, fmt.Errorf("check the YAML syntax")
	}
	obj := &unstructured.Unstructured{}
	if err := kubejson.Unmarshal(data, &obj.Object); err != nil || obj.Object == nil {
		return nil, fmt.Errorf("expected a Kubernetes object")
	}
	if obj.GetKind() == "" {
		return nil, fmt.Errorf("kind must be a non-empty string")
	}
	return obj, nil
}

// A hidden field has no baseline for conflict detection. Refreshing the
// editor will never supply one, even if the live resource has the field.
func validateYAMLDraft(obj *unstructured.Unstructured) error {
	for _, path := range hiddenYAMLFields {
		_, found, err := unstructured.NestedFieldNoCopy(obj.Object, path...)
		if err != nil {
			return fmt.Errorf("invalid YAML: metadata must be a mapping")
		}
		if found {
			return fmt.Errorf("remove %s from the draft (hidden in the YAML tab)", strings.Join(path, "."))
		}
	}
	return nil
}

var errYAMLReviewChanged = errors.New("resource changed since preview, review the changes again")

// Status updates can advance resourceVersion without changing the preview.
// Include the UID so deletion and recreation cannot pass as a status update.
func yamlReviewID(obj *unstructured.Unstructured, before string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(string(obj.GetUID())+"\x00"+before)))
}

func checkYAMLReview(live *unstructured.Unstructured, reviewed string) error {
	var current string
	if live != nil {
		before, err := sanitizedYAML(live)
		if err != nil {
			return err
		}
		current = yamlReviewID(live, before)
	}
	if current != reviewed {
		return errYAMLReviewChanged
	}
	return nil
}

func yamlPatchError(ctx context.Context, ri dynamic.ResourceInterface, live *unstructured.Unstructured, err error) error {
	if apierrors.IsConflict(err) || apierrors.IsNotFound(err) ||
		strings.Contains(err.Error(), "testing value /metadata/resourceVersion failed") {
		return errYAMLReviewChanged
	}
	// The API server can turn a failed JSON Patch test into a generic 422
	// without the failed path. Keep field validation errors intact.
	if apierrors.IsInvalid(err) {
		if status, ok := errors.AsType[*apierrors.StatusError](err); ok {
			if details := status.Status().Details; details != nil && len(details.Causes) > 0 {
				return err
			}
		}
		current, getErr := ri.Get(ctx, live.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(getErr) || (getErr == nil && current.GetResourceVersion() != live.GetResourceVersion()) {
			return errYAMLReviewChanged
		}
	}
	return err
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
			return fmt.Errorf("resource changed at %s, compare your draft with the latest YAML", child)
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
