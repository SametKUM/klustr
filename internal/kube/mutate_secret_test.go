package kube

import (
	"context"
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestPatchSecretValue(t *testing.T) {
	ctx := context.Background()
	const contextName, namespace, name, key = "test-context", "example", "sample", "config.txt"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: namespace, ResourceVersion: "7",
			Labels: map[string]string{"app": "example"},
		},
		Data: map[string][]byte{key: []byte("before"), "unchanged": []byte("keep"), "binary": {0xff}},
	}

	t.Run("only patches the existing text key", func(t *testing.T) {
		client := fake.NewSimpleClientset(secret.DeepCopy())
		manager := &ClientManager{watchers: map[string]*contextWatcher{contextName: {cs: client}}}
		const replacement = " first\nsecond \n"
		if err := manager.PatchSecretValue(ctx, contextName, namespace, name, key, replacement); err != nil {
			t.Fatal(err)
		}
		actions := client.Actions()
		if len(actions) != 2 || actions[0].GetVerb() != "get" {
			t.Fatalf("expected a read followed by a patch, got %v", actions)
		}
		patch, ok := actions[1].(ktesting.PatchAction)
		if !ok || patch.GetPatchType() != types.MergePatchType {
			t.Fatal("expected a JSON merge patch")
		}
		const wantPatch = `{"data":{"config.txt":"IGZpcnN0CnNlY29uZCAK"},"metadata":{"resourceVersion":"7"}}`
		if got := string(patch.GetPatch()); got != wantPatch {
			t.Errorf("patch = %s, want %s", got, wantPatch)
		}
		updated, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		want := secret.DeepCopy()
		want.Data[key] = []byte(replacement)
		if !reflect.DeepEqual(updated.Data, want.Data) || !reflect.DeepEqual(updated.Labels, want.Labels) {
			t.Error("the patch did not preserve the other keys and labels")
		}
		if err := manager.PatchSecretValue(ctx, contextName, namespace, name, key, ""); err != nil {
			t.Fatal(err)
		}
		updated, err = client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if value, exists := updated.Data[key]; !exists || len(value) != 0 {
			t.Error("an empty replacement must keep the key")
		}
	})

	t.Run("rejects read-only contexts before contacting the API", func(t *testing.T) {
		client := fake.NewSimpleClientset(secret.DeepCopy())
		manager := &ClientManager{
			watchers: map[string]*contextWatcher{contextName: {cs: client}},
			readOnly: map[string]bool{contextName: true},
		}
		if err := manager.PatchSecretValue(ctx, contextName, namespace, name, key, "after"); !errors.Is(err, errReadOnly) {
			t.Fatalf("expected a read-only error, got %v", err)
		}
		if len(client.Actions()) != 0 {
			t.Fatal("the read-only operation reached the Kubernetes API")
		}
	})

	for _, invalidKey := range []string{"missing", "binary"} {
		t.Run(invalidKey, func(t *testing.T) {
			client := fake.NewSimpleClientset(secret.DeepCopy())
			manager := &ClientManager{watchers: map[string]*contextWatcher{contextName: {cs: client}}}
			if err := manager.PatchSecretValue(ctx, contextName, namespace, name, invalidKey, "after"); err == nil {
				t.Fatal("expected the edit to be rejected")
			}
			if actions := client.Actions(); len(actions) != 1 || actions[0].GetVerb() != "get" {
				t.Fatalf("only a read should have been issued, got %v", actions)
			}
		})
	}
}
