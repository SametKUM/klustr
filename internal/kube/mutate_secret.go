package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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
	if secret.Immutable != nil && *secret.Immutable {
		return fmt.Errorf("the Secret is immutable; its data cannot change")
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
	if err == nil {
		return nil
	}
	if apierrors.IsConflict(err) {
		return fmt.Errorf("the Secret changed while saving. Review the current value and try again")
	}
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		// Transport, credential and context errors never carry the request body.
		return fmt.Errorf("could not save the Secret value: %w", err)
	}
	return fmt.Errorf("could not save the Secret value: %s", secretPatchRejection(status.Status()))
}

// secretPatchRejection describes a rejected patch without the server's
// message, which validation and admission webhooks can fill with the
// submitted value. The code, the reason and the fields the causes name carry
// no data.
func secretPatchRejection(s metav1.Status) string {
	parts := []string{fmt.Sprintf("HTTP %d", s.Code)}
	if s.Reason != "" {
		parts = append(parts, string(s.Reason))
	}
	msg := "the API server rejected it (" + strings.Join(parts, " ") + ")"
	if s.Details == nil {
		return msg
	}
	causes := make([]string, 0, len(s.Details.Causes))
	for _, c := range s.Details.Causes {
		if c.Field != "" {
			causes = append(causes, fmt.Sprintf("%s: %s", c.Field, c.Type))
		}
	}
	if len(causes) > 0 {
		msg += ": " + strings.Join(causes, ", ")
	}
	return msg
}
