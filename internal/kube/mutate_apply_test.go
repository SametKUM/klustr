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

func TestResourceYAMLDecodeErrorsExcludeDraft(t *testing.T) {
	const marker = "private-test-marker"
	const body = "apiVersion: v1\nmetadata: {name: demo}\nstringData: {key: " + marker + "}\n"
	valid := body + "kind: Secret\n"
	m, dyn := newSaveTestManager(t)
	for _, invalid := range []string{body, body + "kind: 5\n", body + "kind: [", "[" + marker + "]", "!!binary " + marker} {
		for _, pair := range [][2]string{{invalid, valid}, {valid, invalid}} {
			_, err := m.DryRunSaveResourceYAML(context.Background(), "ctx", pair[0], pair[1])
			if err == nil || strings.Contains(err.Error(), marker) {
				t.Fatal("expected a decode error without any draft content")
			}
		}
	}
	if len(dyn.Actions()) != 0 {
		t.Fatal("invalid YAML reached the API")
	}
}

func TestSaveResourceYAMLRejectsHiddenFields(t *testing.T) {
	m, dyn := newSaveTestManager(t, testSecret())
	original := shownYAML(t, testSecret())
	for _, path := range hiddenYAMLFields {
		field := strings.Join(path, ".")
		t.Run(field, func(t *testing.T) {
			obj := mustUnstructured(t, original)
			if err := unstructured.SetNestedField(obj.Object, nil, path...); err != nil {
				t.Fatal(err)
			}
			draft, err := obj.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.DryRunSaveResourceYAML(context.Background(), "ctx", original, string(draft))
			if err == nil || !strings.Contains(err.Error(), "remove "+field+" from the draft") {
				t.Fatalf("expected instructions to remove %s, got %v", field, err)
			}
		})
	}
	if len(dyn.Actions()) != 0 {
		t.Fatal("draft containing hidden fields reached the API")
	}
}

func TestSaveResourceYAMLCRDValues(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.io", Version: "v1", Resource: "counters"}
	crds := []fakeCRD{{gvr: gvr, kind: "Counter"}}
	const manifest = "apiVersion: example.io/v1\nkind: Counter\nmetadata: {name: demo}\nspec: "
	counter := func(spec map[string]any) *unstructured.Unstructured {
		obj := mustUnstructured(t, manifest+"{}")
		obj.SetResourceVersion("1")
		obj.Object["spec"] = spec
		return obj
	}
	for _, tc := range []struct {
		name    string
		before  map[string]any
		after   string
		present bool
	}{
		{"set null", map[string]any{"offset": int64(1)}, "{offset: null}", true},
		{"add null", map[string]any{}, "{offset: null}", true},
		{"remove null", map[string]any{"offset": nil}, "{}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := counter(tc.before)
			m, dyn := fakeCRDManager(t, crds, obj)
			ctx := context.Background()
			if err := m.SaveResourceYAML(ctx, "ctx", shownYAML(t, obj), manifest+tc.after, obj.GetResourceVersion()); err != nil {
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
		const edited = manifest + "{offset: 9007199254740993}"
		obj := counter(map[string]any{"offset": int64(9007199254740992)})
		m, dyn := fakeCRDManager(t, crds, obj)
		if err := m.SaveResourceYAML(context.Background(), "ctx", shownYAML(t, obj), edited, obj.GetResourceVersion()); err != nil {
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
	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited, "7"); err != nil {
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

	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited, "7"); err != nil {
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

	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited, "7"); err != nil {
		t.Fatal(err)
	}

	data, _, _ := unstructured.NestedStringMap(getTestSecret(t, dyn).Object, "data")
	if want := map[string]string{"A": "MQ==", "C": "Mw=="}; !reflect.DeepEqual(data, want) {
		t.Fatalf("data = %v, want %v", data, want)
	}
}

func TestSaveResourceYAMLListEdit(t *testing.T) {
	const original = `apiVersion: apps/v1
kind: Deployment
metadata: {name: demo, namespace: apps}
spec:
  template:
    spec:
      containers:
      - name: app
        image: app:v1
`
	edited := strings.Replace(original, "app:v1", "app:v2", 1)
	ctx := context.Background()
	live := mustUnstructured(t, original)
	live.SetResourceVersion("7")
	preview, _ := newSaveTestManager(t, live)
	diff, err := preview.DryRunSaveResourceYAML(ctx, "ctx", original, edited)
	if err != nil || !strings.Contains(diff.After, "app:v2") {
		t.Fatalf("expected a successful image edit, got %v, %v", diff, err)
	}

	live = mustUnstructured(t, original+"      - name: sidecar\n        image: metrics:v1\n")
	live.SetResourceVersion("8")
	m, dyn := newSaveTestManager(t, live)
	_, err = m.DryRunSaveResourceYAML(ctx, "ctx", original, edited)
	if err == nil || !strings.Contains(err.Error(), "/spec/template/spec/containers") {
		t.Fatalf("expected a conflict on containers, got %v", err)
	}
	if err := m.SaveResourceYAML(ctx, "ctx", original, edited, diff.ResourceVersion); err == nil {
		t.Fatal("save would overwrite the new sidecar")
	}
	for _, action := range dyn.Actions() {
		if action.GetVerb() != "get" {
			t.Fatalf("unexpected %s on conflict", action.GetVerb())
		}
	}
}

func TestSaveResourceYAMLRejectsConcurrentMapChanges(t *testing.T) {
	original := shownYAML(t, testSecret())
	for _, tc := range []struct {
		name, edited string
		live         map[string]string
	}{
		{"delete changed key", strings.Replace(original, "  B: Mg==\n", "", 1), map[string]string{"B": "Mw=="}},
		{"add existing key", strings.Replace(original, "data:\n", "data:\n  C: MQ==\n", 1), map[string]string{"C": "Mw=="}},
		{"delete changed map", strings.Replace(original, "data:\n  A: MQ==\n  B: Mg==\n", "", 1), map[string]string{"C": "Mw=="}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := testSecret()
			if err := unstructured.SetNestedStringMap(live.Object, tc.live, "data"); err != nil {
				t.Fatal(err)
			}
			m, _ := newSaveTestManager(t, live)
			if err := m.SaveResourceYAML(context.Background(), "ctx", original, tc.edited, "7"); err == nil {
				t.Fatal("save would overwrite a concurrent change")
			}
		})
	}
}

func TestSaveResourceYAMLGuardsVersionBetweenGetAndPatch(t *testing.T) {
	m, dyn := newSaveTestManager(t, testSecret())
	original := shownYAML(t, testSecret())
	edited := strings.Replace(original, "  B: Mg==\n", "", 1)
	dyn.PrependReactor("patch", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		newer := testSecret()
		newer.SetResourceVersion("8")
		return false, nil, dyn.Tracker().Update(action.GetResource(), newer, "apps")
	})
	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited, "7"); err == nil {
		t.Fatal("stale patch succeeded")
	}
	if got := getTestSecret(t, dyn); got.GetResourceVersion() != "8" || !reflect.DeepEqual(got.Object["data"], testSecret().Object["data"]) {
		t.Fatal("expected the newer version to remain untouched")
	}
}

func TestDryRunSaveResourceYAMLShowsRemovedKey(t *testing.T) {
	m, dyn := newSaveTestManager(t, testSecret())
	original := shownYAML(t, testSecret())
	edited := strings.Replace(original, "  B: Mg==\n", "", 1)

	diff, err := m.DryRunSaveResourceYAML(context.Background(), "ctx", original, edited)
	if err != nil {
		t.Fatal(err)
	}
	if diff.Action != "update" || diff.Kind != "Secret" || diff.Name != "demo" {
		t.Fatalf("diff = %s %s/%s, want update Secret/demo", diff.Action, diff.Kind, diff.Name)
	}
	if diff.ResourceVersion != "7" {
		t.Fatalf("preview version = %q, want 7", diff.ResourceVersion)
	}
	actions := dyn.Actions()
	opts := actions[len(actions)-1].(clienttesting.PatchActionImpl).GetPatchOptions()
	if !reflect.DeepEqual(opts.DryRun, []string{metav1.DryRunAll}) {
		t.Fatalf("dryRun = %v, want All", opts.DryRun)
	}
	if !strings.Contains(diff.Before, "B: Mg==") {
		t.Fatalf("Before should hold the live key B:\n%s", diff.Before)
	}
	if strings.Contains(diff.After, "B: Mg==") {
		t.Fatalf("After should drop key B:\n%s", diff.After)
	}
}

func TestSaveResourceYAMLRequiresFreshPreview(t *testing.T) {
	ctx := context.Background()
	original := shownYAML(t, testSecret())
	edited := strings.Replace(original, "  B: Mg==\n", "", 1)
	for _, tc := range []struct {
		name, reviewedVersion string
		objects               []runtime.Object
	}{
		{"updated after review", "6", []runtime.Object{testSecret()}},
		{"deleted after review", "7", nil},
		{"created after review", "", []runtime.Object{testSecret()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dyn := newSaveTestManager(t, tc.objects...)
			err := m.SaveResourceYAML(ctx, "ctx", original, edited, tc.reviewedVersion)
			if err == nil || !strings.Contains(err.Error(), "changed since preview") {
				t.Fatalf("expected stale preview error, got %v", err)
			}
			if actions := dyn.Actions(); len(actions) != 1 || actions[0].GetVerb() != "get" {
				t.Fatal("a stale preview must only read the target")
			}
		})
	}
}

func TestSaveResourceYAMLCreateFromDraft(t *testing.T) {
	ctx := context.Background()
	original := shownYAML(t, testSecret())
	edited := strings.Replace(original, "name: demo", "name: copy", 1)
	preview, dyn := newSaveTestManager(t, testSecret())
	diff, err := preview.DryRunSaveResourceYAML(ctx, "ctx", original, edited)
	if err != nil {
		t.Fatal(err)
	}
	if diff.Action != "create" || diff.ResourceVersion != "" || diff.Name != "copy" {
		t.Fatal("expected a create preview for copy")
	}
	actions := dyn.Actions()
	opts := actions[len(actions)-1].(clienttesting.CreateActionImpl).GetCreateOptions()
	if !reflect.DeepEqual(opts.DryRun, []string{metav1.DryRunAll}) {
		t.Fatalf("dryRun = %v, want All", opts.DryRun)
	}

	m, dyn := newSaveTestManager(t, testSecret())
	if err := m.SaveResourceYAML(ctx, "ctx", original, edited, diff.ResourceVersion); err != nil {
		t.Fatal(err)
	}
	actions = dyn.Actions()
	if action := actions[len(actions)-1]; action.GetVerb() != "create" {
		t.Fatalf("expected create, got %s", action.GetVerb())
	}
}

func TestSaveResourceYAMLRefusesReadOnlyContext(t *testing.T) {
	m, _ := newSaveTestManager(t, testSecret())
	m.readOnly = map[string]bool{"ctx": true}
	original := shownYAML(t, testSecret())
	if err := m.SaveResourceYAML(context.Background(), "ctx", original, original, "7"); err != errReadOnly {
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
