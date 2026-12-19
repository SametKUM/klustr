package kube

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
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
			original := shownYAML(t, obj)
			if err := m.SaveResourceYAML(ctx, "ctx", original, manifest+tc.after, yamlReviewID(obj, original)); err != nil {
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
		original := shownYAML(t, obj)
		if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited, yamlReviewID(obj, original)); err != nil {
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
	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited, yamlReviewID(obj, original)); err != nil {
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

	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited, yamlReviewID(testSecret(), original)); err != nil {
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

	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited, yamlReviewID(live, shownYAML(t, live))); err != nil {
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
	if err := m.SaveResourceYAML(ctx, "ctx", original, edited, diff.ReviewID); err == nil {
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
			if err := m.SaveResourceYAML(context.Background(), "ctx", original, tc.edited, yamlReviewID(live, shownYAML(t, live))); err == nil {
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
	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited, yamlReviewID(testSecret(), original)); err != errYAMLReviewChanged {
		t.Fatalf("expected a review prompt after the failed version test, got %v", err)
	}
	if got := getTestSecret(t, dyn); got.GetResourceVersion() != "8" || !reflect.DeepEqual(got.Object["data"], testSecret().Object["data"]) {
		t.Fatal("expected the newer version to remain untouched")
	}
}

func TestYAMLPatchGenericInvalidResponse(t *testing.T) {
	invalid := apierrors.NewGenericServerResponse(http.StatusUnprocessableEntity, "", schema.GroupResource{}, "", "", 0, false)
	for _, tc := range []struct {
		name, version string
		want          error
	}{
		{"version changed", "8", errYAMLReviewChanged},
		{"validation error", "7", invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := testSecret()
			current.SetResourceVersion(tc.version)
			_, dyn := newSaveTestManager(t, current)
			ri := dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace("apps")
			if err := yamlPatchError(context.Background(), ri, testSecret(), invalid); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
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
	if diff.ReviewID == "" || diff.ReviewID != yamlReviewID(testSecret(), diff.Before) {
		t.Fatal("review ID must identify the original object and visible YAML")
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
	reviewID := yamlReviewID(testSecret(), original)
	changed := testSecret()
	changed.SetResourceVersion("8")
	changed.SetLabels(map[string]string{"added": "later"})
	recreated := testSecret()
	recreated.SetUID("replacement")
	recreated.SetResourceVersion("9")
	for _, tc := range []struct {
		name, reviewID string
		objects        []runtime.Object
	}{
		{"updated after review", reviewID, []runtime.Object{changed}},
		{"recreated after review", reviewID, []runtime.Object{recreated}},
		{"deleted after review", reviewID, nil},
		{"created after review", "", []runtime.Object{testSecret()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dyn := newSaveTestManager(t, tc.objects...)
			err := m.SaveResourceYAML(ctx, "ctx", original, edited, tc.reviewID)
			if err == nil || !strings.Contains(err.Error(), "changed since preview") {
				t.Fatalf("expected stale preview error, got %v", err)
			}
			if actions := dyn.Actions(); len(actions) != 1 || actions[0].GetVerb() != "get" {
				t.Fatal("a stale preview must only read the target")
			}
		})
	}
}

func TestSaveResourceYAMLAllowsStatusChangesAfterReview(t *testing.T) {
	ctx := context.Background()
	obj := mustUnstructured(t, "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: demo, namespace: apps}\nspec: {paused: false}")
	obj.SetUID("demo-uid")
	obj.SetResourceVersion("7")
	original := shownYAML(t, obj)
	edited := strings.Replace(original, "paused: false", "paused: true", 1)
	preview, _ := newSaveTestManager(t, obj)
	diff, err := preview.DryRunSaveResourceYAML(ctx, "ctx", original, edited)
	if err != nil {
		t.Fatal(err)
	}
	obj.SetResourceVersion("8")
	obj.Object["status"] = map[string]any{"readyReplicas": int64(2)}
	obj.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "controller"}})
	m, dyn := newSaveTestManager(t, obj)
	if err := m.SaveResourceYAML(ctx, "ctx", original, edited, diff.ReviewID); err != nil {
		t.Fatal(err)
	}
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	got, err := dyn.Resource(gvr).Namespace("apps").Get(ctx, "demo", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	paused, _, _ := unstructured.NestedBool(got.Object, "spec", "paused")
	if !paused || !reflect.DeepEqual(got.Object["status"], obj.Object["status"]) {
		t.Fatal("expected the spec edit and the latest controller status")
	}
}

func TestSaveResourceYAMLRetargetPinsDestinationVersion(t *testing.T) {
	original := shownYAML(t, testSecret())
	edited := strings.Replace(original, "name: demo", "name: copy", 1)
	target := testSecret()
	target.SetName("copy")
	target.SetUID("copy-uid")
	target.SetResourceVersion("12")
	m, dyn := newSaveTestManager(t, target)
	dyn.PrependReactor("patch", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		patch := action.(clienttesting.PatchAction)
		var obj unstructured.Unstructured
		if err := obj.UnmarshalJSON(patch.GetPatch()); err != nil {
			t.Fatal(err)
		}
		if patch.GetPatchType() != types.ApplyPatchType || obj.GetResourceVersion() != "12" {
			t.Fatal("retargeted apply must use the current destination version")
		}
		return true, target, nil
	})
	reviewID := yamlReviewID(target, shownYAML(t, target))
	if err := m.SaveResourceYAML(context.Background(), "ctx", original, edited, reviewID); err != nil {
		t.Fatal(err)
	}
	if actions := dyn.Actions(); len(actions) != 2 || actions[1].GetVerb() != "patch" {
		t.Fatal("expected a patch to the destination")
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
	if diff.Action != "create" || diff.ReviewID != "" || diff.Name != "copy" {
		t.Fatal("expected a create preview for copy")
	}
	actions := dyn.Actions()
	opts := actions[len(actions)-1].(clienttesting.CreateActionImpl).GetCreateOptions()
	if !reflect.DeepEqual(opts.DryRun, []string{metav1.DryRunAll}) {
		t.Fatalf("dryRun = %v, want All", opts.DryRun)
	}

	m, dyn := newSaveTestManager(t, testSecret())
	if err := m.SaveResourceYAML(ctx, "ctx", original, edited, diff.ReviewID); err != nil {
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
	if err := m.SaveResourceYAML(context.Background(), "ctx", original, original, ""); err != errReadOnly {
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
