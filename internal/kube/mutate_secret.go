package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// PatchSecretValue replaces an existing text key without submitting the rest of the Secret.
func (m *ClientManager) PatchSecretValue(ctx context.Context, contextName, namespace, name, key, value string) error {
	if err := m.assertWritable(contextName); err != nil {
		return err
	}
	w, ok := m.watcher(contextName)
	if !ok {
		return fmt.Errorf("no active watch for context %q", contextName)
	}
	secrets := w.cs.CoreV1().Secrets(namespace)
	secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	current, ok := secret.Data[key]
	if !ok {
		return fmt.Errorf("the Secret no longer has key %q", key)
	}
	if !utf8.Valid(current) {
		return fmt.Errorf("key %q contains binary data", key)
	}

	// The resource version prevents recreating a key removed after the read.
	// The JSON encoder base64-encodes the bytes, including an empty value.
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]string{"resourceVersion": secret.ResourceVersion},
		"data":     map[string][]byte{key: []byte(value)},
	})
	if err != nil {
		return err
	}
	_, err = secrets.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "klustr"})
	if apierrors.IsConflict(err) {
		return fmt.Errorf("the Secret changed while saving. Review the current value and try again")
	}
	if err != nil {
		// A validation or admission error can echo submitted data.
		return fmt.Errorf("could not save the Secret value (%s)", apierrors.ReasonForError(err))
	}
	return nil
}
