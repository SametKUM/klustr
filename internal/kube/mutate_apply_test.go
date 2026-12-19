package kube

import (
	"context"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestSaveResourceYAMLCRDValues(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "counters"}
	crds := []fakeCRD{{gvr: gvr, kind: "Counter"}}
	const manifest = "apiVersion: example.io/v1\nkind: Counter\nmetadata: {name: demo}\nspec: "
	for _, tc := range []struct {
		name, before, after string
		present             bool
	}{
		{"set null", "{offset: 1}", "{offset: null}", true},
		{"add null", "{}", "{offset: null}", true},
		{"remove null", "{offset: null}", "{}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dyn := fakeCRDManager(t, crds, mustUnstructured(t, manifest+tc.before))
			ctx := context.Background()
			if err := m.SaveResourceYAML(ctx, "ctx", manifest+tc.before, manifest+tc.after); err != nil {
				t.Fatal(err)
			}
			got, err := dyn.Resource(gvr).Get(ctx, "demo", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			value, present, err := unstructured.NestedFieldNoCopy(got.Object, "spec", "offset")
			if err != nil || present != tc.present || value != nil {
				t.Fatalf("offset = %v, present = %t, err = %v", value, present, err)
			}
		})
	}

	t.Run("large integer", func(t *testing.T) {
		const original = manifest + "{offset: 9007199254740992}"
		const edited = manifest + "{offset: 9007199254740993}"
		m, dyn := fakeCRDManager(t, crds, mustUnstructured(t, original))
		if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited); err != nil {
			t.Fatal(err)
		}
		// Check the wire representation before the fake client decodes numbers.
		actions := dyn.Actions()
		patch := actions[len(actions)-1].(clienttesting.PatchAction).GetPatch()
		if !strings.Contains(string(patch), `"value":9007199254740993`) {
			t.Fatalf("patch lost integer precision: %s", patch)
		}
	})
}

func TestSaveResourceYAMLEscapesPaths(t *testing.T) {
	obj := testSecret()
	obj.SetAnnotations(map[string]string{"example.io/key": "old"})
	m, dyn := newSaveTestManager(t, obj)
	original := shownYAML(t, obj)
	edited := strings.Replace(original, "example.io/key: old", "example.io/key: new", 1)
	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited); err != nil {
		t.Fatal(err)
	}
	if got := getTestSecret(t, dyn).GetAnnotations()["example.io/key"]; got != "new" {
		t.Fatalf("annotation = %q, want new", got)
	}
}

// A deleted key goes away; fields the tab hides stay.
func TestSaveResourceYAMLRemovesDeletedKey(t *testing.T) {
	m, dyn := newSaveTestManager(t, testSecret())
	original := shownYAML(t, testSecret())
	edited := strings.Replace(original, "  B: Mg==\n", "", 1)

	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited); err != nil {
		t.Fatal(err)
	}

	got := getTestSecret(t, dyn)
	data, _, _ := unstructured.NestedStringMap(got.Object, "data")
	if want := map[string]string{"A": "MQ=="}; !reflect.DeepEqual(data, want) {
		t.Fatalf("data = %v, want %v", data, want)
	}
	if len(got.GetOwnerReferences()) != 1 {
		t.Fatalf("ownerReferences = %v, want the live one kept", got.GetOwnerReferences())
	}
}

// Changes made after the tab loaded are not reverted.
func TestSaveResourceYAMLKeepsChangesMadeSinceLoad(t *testing.T) {
	shown := testSecret()
	live := testSecret()
	if err := unstructured.SetNestedField(live.Object, "Mw==", "data", "C"); err != nil {
		t.Fatal(err)
	}
	m, dyn := newSaveTestManager(t, live)
	original := shownYAML(t, shown)
	edited := strings.Replace(original, "  B: Mg==\n", "", 1)

	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited); err != nil {
		t.Fatal(err)
	}

	data, _, _ := unstructured.NestedStringMap(getTestSecret(t, dyn).Object, "data")
	if want := map[string]string{"A": "MQ==", "C": "Mw=="}; !reflect.DeepEqual(data, want) {
		t.Fatalf("data = %v, want %v", data, want)
	}
}

func TestDryRunSaveResourceYAMLShowsRemovedKey(t *testing.T) {
	m, _ := newSaveTestManager(t, testSecret())
	original := shownYAML(t, testSecret())
	edited := strings.Replace(original, "  B: Mg==\n", "", 1)

	diff, err := m.DryRunSaveResourceYAML(context.Background(), "ctx", original, edited)
	if err != nil {
		t.Fatal(err)
	}
	if diff.Action != "update" || diff.Kind != "Secret" || diff.Name != "demo" {
		t.Fatalf("diff = %s %s/%s, want update Secret/demo", diff.Action, diff.Kind, diff.Name)
	}
	if !strings.Contains(diff.Before, "B: Mg==") {
		t.Fatalf("Before should hold the live key B:\n%s", diff.Before)
	}
	if strings.Contains(diff.After, "B: Mg==") {
		t.Fatalf("After should drop key B:\n%s", diff.After)
	}
}

func TestSaveResourceYAMLRefusesReadOnlyContext(t *testing.T) {
	m, _ := newSaveTestManager(t, testSecret())
	m.readOnly = map[string]bool{"ctx": true}
	original := shownYAML(t, testSecret())
	if err := m.SaveResourceYAML(context.Background(), "ctx", original, original); err != errReadOnly {
		t.Fatalf("err = %v, want errReadOnly", err)
	}
}

func newSaveTestManager(t *testing.T, objs ...runtime.Object) (*ClientManager, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), objs...)
	return &ClientManager{watchers: map[string]*contextWatcher{"ctx": {dyn: dyn}}}, dyn
}

// shownYAML is the YAML the tab displays for obj.
func shownYAML(t *testing.T, obj *unstructured.Unstructured) string {
	t.Helper()
	out, err := sanitizedYAML(obj)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func getTestSecret(t *testing.T, dyn *dynamicfake.FakeDynamicClient) *unstructured.Unstructured {
	t.Helper()
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	got, err := dyn.Resource(gvr).Namespace("apps").Get(context.Background(), "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func testSecret() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":            "demo",
			"namespace":       "apps",
			"uid":             "u-1",
			"resourceVersion": "7",
			"ownerReferences": []any{map[string]any{
				"apiVersion": "v1", "kind": "ConfigMap", "name": "owner", "uid": "o-1",
			}},
			"managedFields": []any{map[string]any{"manager": "kubectl", "operation": "Apply"}},
		},
		"type": "Opaque",
		"data": map[string]any{"A": "MQ==", "B": "Mg=="},
	}}
}
