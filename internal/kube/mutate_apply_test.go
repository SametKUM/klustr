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
)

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
