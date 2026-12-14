package kube

import (
	"context"
	"errors"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
)

var errNoWatcher = errors.New("no active watcher for context")

type ClusterResource struct {
	Usage       int64 `json:"usage"`
	Requests    int64 `json:"requests"`
	Limits      int64 `json:"limits"`
	Allocatable int64 `json:"allocatable"`
	Capacity    int64 `json:"capacity"`
}

type ClusterPods struct {
	Usage       int `json:"usage"`
	Allocatable int `json:"allocatable"`
	Capacity    int `json:"capacity"`
}

type ClusterOverview struct {
	CPU              ClusterResource `json:"cpu"`
	Memory           ClusterResource `json:"memory"`
	Pods             ClusterPods     `json:"pods"`
	NodeCount        int             `json:"nodeCount"`
	PodCount         int             `json:"podCount"`
	NamespaceCount   int             `json:"namespaceCount"`
	MetricsAvailable bool            `json:"metricsAvailable"`
	MetricsError     string          `json:"metricsError,omitempty"`
}

// WorkloadHealth is one Workloads Overview card: how many objects of a kind are
// expected to run, how many are healthy, and how many are deliberately inactive
// (suspended CronJobs), which the card shows apart from the unhealthy ones.
type WorkloadHealth struct {
	Kind    string `json:"kind"`
	Total   int    `json:"total"`
	Healthy int    `json:"healthy"`
	Neutral int    `json:"neutral"`
}

type workloadState int

const (
	workloadUnhealthy workloadState = iota
	workloadHealthy
	workloadNeutral
	// workloadSkipped is scaled to zero: idle on purpose and kept out of the
	// total, so it never shows as unhealthy.
	workloadSkipped
)

// WorkloadsOverview refreshes on every workload change. Count directly in the
// informer caches so we never project, format or sort rows for the eight cards.
func (m *ClientManager) WorkloadsOverview(contextName, namespace string) []WorkloadHealth {
	w, _ := m.watcher(contextName)
	namespaces := splitNamespaces(namespace)
	if namespaces == nil {
		namespaces = []string{namespace}
	}
	return []WorkloadHealth{
		tallyWorkloads(w, namespaces, "Pod", podWorkloadState),
		tallyWorkloads(w, namespaces, "Deployment", func(d *appsv1.Deployment) workloadState {
			return replicaState(ptr.Deref(d.Spec.Replicas, 0), d.Status.ReadyReplicas)
		}),
		tallyWorkloads(w, namespaces, "StatefulSet", func(s *appsv1.StatefulSet) workloadState {
			return replicaState(ptr.Deref(s.Spec.Replicas, 0), s.Status.ReadyReplicas)
		}),
		tallyWorkloads(w, namespaces, "DaemonSet", func(d *appsv1.DaemonSet) workloadState {
			return replicaState(d.Status.DesiredNumberScheduled, d.Status.NumberReady)
		}),
		tallyWorkloads(w, namespaces, "ReplicaSet", func(r *appsv1.ReplicaSet) workloadState {
			return replicaState(ptr.Deref(r.Spec.Replicas, 0), r.Status.ReadyReplicas)
		}),
		tallyWorkloads(w, namespaces, "ReplicationController", func(r *corev1.ReplicationController) workloadState {
			return replicaState(ptr.Deref(r.Spec.Replicas, 0), r.Status.ReadyReplicas)
		}),
		tallyWorkloads(w, namespaces, "Job", func(j *batchv1.Job) workloadState {
			if jobStatus(j) == "Failed" {
				return workloadUnhealthy
			}
			return workloadHealthy
		}),
		tallyWorkloads(w, namespaces, "CronJob", func(c *batchv1.CronJob) workloadState {
			if ptr.Deref(c.Spec.Suspend, false) {
				return workloadNeutral
			}
			return workloadHealthy
		}),
	}
}

func tallyWorkloads[T any](w *contextWatcher, namespaces []string, kind string, classify func(T) workloadState) WorkloadHealth {
	h := WorkloadHealth{Kind: kind}
	if w == nil {
		return h
	}
	f := w.factoryFor(kind)
	if f == nil {
		return h
	}
	// ListAllByNamespace uses the same index and all-namespaces fallback as
	// the generated listers, without collecting a second slice of objects.
	indexer := w.bindings[kind].pick(f).GetIndexer()
	for _, ns := range namespaces {
		before := h
		err := cache.ListAllByNamespace(indexer, ns, labels.Everything(), func(obj any) {
			switch classify(obj.(T)) {
			case workloadSkipped:
				return
			case workloadHealthy:
				h.Healthy++
			case workloadNeutral:
				h.Neutral++
			}
			h.Total++
		})
		if err != nil {
			h = before
		}
	}
	return h
}

func podWorkloadState(p *corev1.Pod) workloadState {
	switch derivePodStatus(p) {
	case "Succeeded", "Completed":
		return workloadHealthy
	case "Running":
		ready, _ := podContainerCounts(p)
		if ready > 0 && ready == len(p.Spec.Containers) {
			return workloadHealthy
		}
	}
	return workloadUnhealthy
}

func replicaState(desired, ready int32) workloadState {
	switch {
	case desired == 0:
		return workloadSkipped
	case ready == desired:
		return workloadHealthy
	}
	return workloadUnhealthy
}

func (m *ClientManager) GetClusterOverview(ctx context.Context, contextName string) (*ClusterOverview, error) {
	m.mu.Lock()
	w, ok := m.watchers[contextName]
	m.mu.Unlock()
	if !ok {
		return nil, errNoWatcher
	}

	overview := &ClusterOverview{
		CPU:    ClusterResource{Usage: -1},
		Memory: ClusterResource{Usage: -1},
	}

	var nodes []*corev1.Node
	if f := w.factoryFor("Node"); f != nil {
		nodes, _ = f.Core().V1().Nodes().Lister().List(labels.Everything())
	}
	for _, n := range nodes {
		if q, ok := n.Status.Capacity[corev1.ResourceCPU]; ok {
			overview.CPU.Capacity += q.MilliValue()
		}
		if q, ok := n.Status.Allocatable[corev1.ResourceCPU]; ok {
			overview.CPU.Allocatable += q.MilliValue()
		}
		if q, ok := n.Status.Capacity[corev1.ResourceMemory]; ok {
			overview.Memory.Capacity += q.Value()
		}
		if q, ok := n.Status.Allocatable[corev1.ResourceMemory]; ok {
			overview.Memory.Allocatable += q.Value()
		}
		if q, ok := n.Status.Capacity[corev1.ResourcePods]; ok {
			overview.Pods.Capacity += int(q.Value())
		}
		if q, ok := n.Status.Allocatable[corev1.ResourcePods]; ok {
			overview.Pods.Allocatable += int(q.Value())
		}
		overview.NodeCount++
	}

	var pods []*corev1.Pod
	if f := w.factoryFor("Pod"); f != nil {
		pods, _ = f.Core().V1().Pods().Lister().List(labels.Everything())
	}
	overview.PodCount = len(pods)
	for _, p := range pods {
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		cpuReq, cpuLim, memReq, memLim := podResourceTotals(p)
		overview.CPU.Requests += cpuReq
		overview.CPU.Limits += cpuLim
		overview.Memory.Requests += memReq
		overview.Memory.Limits += memLim
		overview.Pods.Usage++
	}

	if f := w.factoryFor("Namespace"); f != nil {
		namespaces, _ := f.Core().V1().Namespaces().Lister().List(labels.Everything())
		overview.NamespaceCount = len(namespaces)
	}

	// Skip the (doomed, timeout-prone) cluster-wide metrics List during the
	// cooldown after a recent unavailable response, re-probing at most once a
	// minute instead of on every ~15s poll.
	if m.metrics.metricsUnavailable(contextName) {
		overview.MetricsError = "metrics.k8s.io API is not available"
		return overview, nil
	}
	mc, err := m.metricsClient(contextName)
	if err != nil {
		overview.MetricsError = err.Error()
		return overview, nil
	}
	list, err := m.clusterPodMetrics(ctx, mc, contextName)
	if err != nil {
		if apierrors.IsNotFound(err) || apierrors.IsServiceUnavailable(err) {
			m.metrics.setMetricsAvailable(contextName, mc, false)
			overview.MetricsError = "metrics.k8s.io API is not available"
		} else {
			overview.MetricsError = err.Error()
		}
		return overview, nil
	}
	m.metrics.setMetricsAvailable(contextName, mc, true)

	var cpuUsage, memUsage int64
	for i := range list.Items {
		pm := &list.Items[i]
		for _, c := range pm.Containers {
			if q, ok := c.Usage["cpu"]; ok {
				cpuUsage += q.MilliValue()
			}
			if q, ok := c.Usage["memory"]; ok {
				memUsage += q.Value()
			}
		}
	}
	overview.CPU.Usage = cpuUsage
	overview.Memory.Usage = memUsage
	overview.MetricsAvailable = true
	return overview, nil
}
