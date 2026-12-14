package kube

import (
	"fmt"
	"reflect"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestWorkloadsOverview(t *testing.T) {
	w := newBenchPodWatcher(t, 0)
	w.started = nil
	m := &ClientManager{watchers: map[string]*contextWatcher{"test": w}}
	add := func(kind string, objects ...metav1.Object) {
		t.Helper()
		store := w.bindings[kind].pick(w.factory).GetStore()
		for i, obj := range objects {
			obj.SetName(fmt.Sprintf("item-%d", i))
			obj.SetNamespace("one")
			if err := store.Add(obj); err != nil {
				t.Fatal(err)
			}
		}
	}

	pod := func(phase corev1.PodPhase, ready, total int) *corev1.Pod {
		p := &corev1.Pod{Status: corev1.PodStatus{Phase: phase}}
		for i := range total {
			name := fmt.Sprintf("app-%d", i)
			p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: name})
			p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, corev1.ContainerStatus{Name: name, Ready: i < ready})
		}
		return p
	}
	completed := pod(corev1.PodSucceeded, 0, 1)
	completed.Status.ContainerStatuses[0].State.Terminated = &corev1.ContainerStateTerminated{Reason: "Completed"}
	crashing := pod(corev1.PodRunning, 0, 1)
	crashing.Status.ContainerStatuses[0].State.Waiting = &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}
	add("Pod", pod(corev1.PodRunning, 2, 2), pod(corev1.PodRunning, 1, 2), pod(corev1.PodRunning, 0, 0),
		completed, pod(corev1.PodSucceeded, 0, 1), crashing, pod(corev1.PodPending, 0, 1))

	deployment := func(ready, desired int32) *appsv1.Deployment {
		return &appsv1.Deployment{
			Spec:   appsv1.DeploymentSpec{Replicas: &desired},
			Status: appsv1.DeploymentStatus{ReadyReplicas: ready},
		}
	}
	add("Deployment", deployment(3, 3), deployment(1, 3), deployment(0, 0), deployment(4, 3), &appsv1.Deployment{})
	add("StatefulSet", &appsv1.StatefulSet{
		Spec:   appsv1.StatefulSetSpec{Replicas: ptr.To(int32(1))},
		Status: appsv1.StatefulSetStatus{ReadyReplicas: 1},
	}, &appsv1.StatefulSet{})
	add("DaemonSet",
		&appsv1.DaemonSet{Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 3, NumberReady: 3}},
		&appsv1.DaemonSet{Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 3, NumberReady: 2}},
		&appsv1.DaemonSet{})
	add("ReplicaSet", &appsv1.ReplicaSet{
		Spec:   appsv1.ReplicaSetSpec{Replicas: ptr.To(int32(2))},
		Status: appsv1.ReplicaSetStatus{ReadyReplicas: 2},
	}, &appsv1.ReplicaSet{Spec: appsv1.ReplicaSetSpec{Replicas: ptr.To(int32(0))}}, &appsv1.ReplicaSet{})
	add("ReplicationController", &corev1.ReplicationController{Spec: corev1.ReplicationControllerSpec{
		Replicas: ptr.To(int32(1)), Template: &corev1.PodTemplateSpec{},
	}})
	job := func(condition batchv1.JobConditionType) *batchv1.Job {
		return &batchv1.Job{Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: condition, Status: corev1.ConditionTrue}}}}
	}
	add("Job", job(batchv1.JobComplete), &batchv1.Job{Status: batchv1.JobStatus{Active: 1}}, job(batchv1.JobFailed))
	add("CronJob", &batchv1.CronJob{}, &batchv1.CronJob{Spec: batchv1.CronJobSpec{Suspend: ptr.To(true)}})

	got := m.WorkloadsOverview("test", "")
	want := []WorkloadHealth{
		{Kind: "Pod", Total: 7, Healthy: 3},
		{Kind: "Deployment", Total: 3, Healthy: 1},
		{Kind: "StatefulSet", Total: 1, Healthy: 1},
		{Kind: "DaemonSet", Total: 2, Healthy: 1},
		{Kind: "ReplicaSet", Total: 1, Healthy: 1},
		{Kind: "ReplicationController", Total: 1, Healthy: 0},
		{Kind: "Job", Total: 3, Healthy: 2},
		{Kind: "CronJob", Total: 2, Healthy: 1, Neutral: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("WorkloadsOverview:\n got %+v\nwant %+v", got, want)
	}
}

func TestWorkloadsOverviewNamespaceAndAccess(t *testing.T) {
	w := newBenchPodWatcher(t, 40)
	w.started = nil
	m := &ClientManager{watchers: map[string]*contextWatcher{"test": w}}
	for selection, total := range map[string]int{"": 40, "ns-01": 2, "ns-03,,ns-01,ns-03": 4, ",,": 0, "missing": 0} {
		got := m.WorkloadsOverview("test", selection)[0]
		if got != (WorkloadHealth{Kind: "Pod", Total: total, Healthy: total}) {
			t.Errorf("selection %q: got %+v, want %d healthy pods", selection, got, total)
		}
	}
	w.scoped = informers.NewSharedInformerFactory(fake.NewClientset(), 0)
	if err := w.scoped.Core().V1().Pods().Informer().GetStore().Add(makePod(0)); err != nil {
		t.Fatal(err)
	}
	w.access = &contextAccess{kinds: map[string]KindAccess{"Pod": {Mode: AccessNamespaced, Namespace: "ns-00"}}}
	if got := m.WorkloadsOverview("test", "")[0]; got.Total != 1 {
		t.Errorf("scoped access: got %+v, want only the scoped pod", got)
	}
	w.access.kinds["Pod"] = KindAccess{Mode: AccessDenied}
	if got := m.WorkloadsOverview("test", "")[0]; got.Total != 0 {
		t.Errorf("denied access: got %+v, want no pods", got)
	}
}

func TestWorkloadsOverviewWithoutWatcherReportsEveryKindEmpty(t *testing.T) {
	m := &ClientManager{watchers: map[string]*contextWatcher{}}
	got := m.WorkloadsOverview("missing", "")
	kinds := make([]string, 0, len(got))
	for _, h := range got {
		if h.Total != 0 || h.Healthy != 0 || h.Neutral != 0 {
			t.Fatalf("%s without a watcher = %+v, want zeros", h.Kind, h)
		}
		kinds = append(kinds, h.Kind)
	}
	want := []string{"Pod", "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "ReplicationController", "Job", "CronJob"}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
}
