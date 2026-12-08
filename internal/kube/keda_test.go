package kube

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestParseKEDAMetricIndex(t *testing.T) {
	cases := []struct {
		name string
		want int
		ok   bool
	}{
		{"s0-prometheus-rate_in", 0, true},
		{"s12-cron-UTC-08xxx-20xxx", 12, true},
		{"s3-", 3, true},
		{"s-prometheus", 0, false},
		{"sqs-queue-depth", 0, false},
		{"S0-prometheus", 0, false},
		{"external-metric", 0, false},
		{"s3", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		got, ok := parseKEDAMetricIndex(c.name)
		if got != c.want || ok != c.ok {
			t.Errorf("parseKEDAMetricIndex(%q) = %d, %v; want %d, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestKEDATriggerLabel(t *testing.T) {
	cases := []struct {
		desc     string
		trigger  map[string]any
		wantText string
		wantName string
	}{
		{
			desc: "named trigger keeps only the replica-relevant metadata",
			trigger: map[string]any{"type": "prometheus", "name": "rate", "metadata": map[string]any{
				"serverAddress": "http://prometheus:9090", "metricName": "rate_in", "threshold": "10",
			}},
			wantText: "prometheus (metricName=rate_in threshold=10)",
			wantName: "rate",
		},
		{
			desc: "unnamed trigger falls back to its type, keys in a fixed order",
			trigger: map[string]any{"type": "cron", "metadata": map[string]any{
				"timezone": "UTC", "desiredReplicas": "5", "end": "0 20 * * *", "start": "0 8 * * *",
			}},
			wantText: "cron (start=0 8 * * * end=0 20 * * * desiredReplicas=5 timezone=UTC)",
			wantName: "cron",
		},
		{
			desc: "numbers decoded from JSON",
			trigger: map[string]any{"type": "kafka", "metadata": map[string]any{
				"topic": "orders", "lagThreshold": int64(50), "activationLagThreshold": 0.5,
			}},
			wantText: "kafka (topic=orders lagThreshold=50 activationLagThreshold=0.5)",
			wantName: "kafka",
		},
		{
			desc:     "unknown type uses the generic keys",
			trigger:  map[string]any{"type": "metrics-api", "metadata": map[string]any{"url": "http://api/metrics", "value": "3"}},
			wantText: "metrics-api (value=3)",
			wantName: "metrics-api",
		},
		{
			desc:     "unsupported value types are dropped",
			trigger:  map[string]any{"type": "prometheus", "metadata": map[string]any{"threshold": []any{"10"}}},
			wantText: "prometheus",
			wantName: "prometheus",
		},
		{
			desc:     "no metadata",
			trigger:  map[string]any{"type": "cpu"},
			wantText: "cpu",
			wantName: "cpu",
		},
		{
			desc:     "no type",
			trigger:  map[string]any{},
			wantText: "trigger",
			wantName: "trigger",
		},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			text, name := kedaTriggerLabel(c.trigger)
			if text != c.wantText || name != c.wantName {
				t.Fatalf("got (%q, %q), want (%q, %q)", text, name, c.wantText, c.wantName)
			}
		})
	}
}

func TestEnrichKEDAMetrics(t *testing.T) {
	so := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"triggers": []any{
			map[string]any{"type": "prometheus", "name": "rate", "metadata": map[string]any{"threshold": "10"}},
			map[string]any{"type": "cron", "metadata": map[string]any{"desiredReplicas": "5"}},
		}},
	}}
	metrics := []HPAMetricTarget{
		{Name: "s1-cron-UTC-08xxx-20xxx", Current: 1, Target: 1, Text: "external", Reading: "1 / 1", Source: "external"},
		{Name: "cpu", Current: 40, Target: 75, Text: "resource", Reading: "40% / 75%", Source: "resource"},
		{Name: "s5-removed-trigger", Text: "external", Source: "external"},
		{Name: "s0-prometheus-rate_in", Current: 8, Target: 10, Text: "external", Reading: "8 / 10", Source: "external"},
	}
	want := []HPAMetricTarget{
		{Name: "cron", Current: 1, Target: 1, Text: "cron (desiredReplicas=5)", Reading: "1 / 1", Source: "keda"},
		metrics[1],
		metrics[2],
		{Name: "rate", Current: 8, Target: 10, Text: "prometheus (threshold=10)", Reading: "8 / 10", Source: "keda"},
	}
	if got := enrichKEDAMetrics(metrics, so); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}

	untouched := []HPAMetricTarget{{Name: "s0-prometheus-rate_in", Text: "external", Source: "external"}}
	for desc, so := range map[string]*unstructured.Unstructured{
		"no ScaledObject": nil,
		"no triggers":     {Object: map[string]any{"spec": map[string]any{}}},
	} {
		got := enrichKEDAMetrics(append([]HPAMetricTarget(nil), untouched...), so)
		if !reflect.DeepEqual(got, untouched) {
			t.Errorf("%s: got %+v, want the metrics unchanged", desc, got)
		}
	}
}

func TestScaledObjectLookupUsesTheStartedVersion(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "keda.sh", Version: "v1beta1", Resource: "scaledobjects"}
	so := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "keda.sh/v1beta1",
		"kind":       "ScaledObject",
		"metadata":   map[string]any{"name": "worker", "namespace": "apps"},
	}}
	m, _ := fakeCRDManager(t, []fakeCRD{{gvr: gvr, kind: "ScaledObject", namespaced: true}})
	startFakeCRWatch(t, m, gvr, so)
	if _, ok := m.watchers["ctx"].scaledObjectByName("apps", "worker"); !ok {
		t.Fatal("ScaledObject cached at the started version was not found")
	}
}
