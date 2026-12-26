package kube

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	corelisters "k8s.io/client-go/listers/core/v1"
)

var errForwardSync = errors.New("waiting for Services and Pods to sync")

type ServiceForwardPort struct {
	Name        string `json:"name"`
	Port        int32  `json:"port"`
	Target      string `json:"target"`
	Protocol    string `json:"protocol"`
	TLSRequired bool   `json:"tlsRequired"`
	Ready       int    `json:"ready"`
}

type forwardTarget struct {
	name string
	uid  types.UID
	port uint16
}

type forwardPort struct {
	ServiceForwardPort
	targets []forwardTarget
}

func (m *ClientManager) ServiceForwardPorts(contextName, namespace, name string) ([]ServiceForwardPort, error) {
	ports, err := m.forwardPorts(contextName, namespace, name)
	if err != nil {
		return nil, err
	}
	out := make([]ServiceForwardPort, 0, len(ports))
	for _, p := range ports {
		out = append(out, p.ServiceForwardPort)
	}
	return out, nil
}

func (m *ClientManager) forwardPorts(contextName, namespace, name string) ([]forwardPort, error) {
	w, ok := m.watcher(contextName)
	if !ok {
		return nil, fmt.Errorf("no active watch for context %q", contextName)
	}
	sf := w.factoryFor("Service")
	if sf == nil {
		return nil, errKindNoAccess("Service")
	}
	pods, err := m.forwardPods(contextName)
	if err != nil {
		return nil, err
	}
	services := sf.Core().V1().Services()
	if !services.Informer().HasSynced() {
		return nil, errForwardSync
	}
	svc, err := services.Lister().Services(namespace).Get(name)
	if err != nil {
		return nil, err
	}
	if len(svc.Spec.Selector) == 0 || svc.Spec.Type == corev1.ServiceTypeExternalName {
		return nil, fmt.Errorf("cannot forward a Service without a Pod selector")
	}
	matches, err := pods.Pods(namespace).List(labels.SelectorFromSet(svc.Spec.Selector))
	if err != nil {
		return nil, err
	}
	return resolveForwardPorts(svc, matches)
}

// forwardPods returns the context's Pod lister once its cache is filled. A
// replacement watcher starts with empty caches; its post-sync touches refresh
// the route again, even when the initial LIST is empty.
func (m *ClientManager) forwardPods(contextName string) (corelisters.PodLister, error) {
	w, ok := m.watcher(contextName)
	if !ok {
		return nil, fmt.Errorf("no active watch for context %q", contextName)
	}
	f := w.factoryFor("Pod")
	if f == nil {
		return nil, errKindNoAccess("Pod")
	}
	pods := f.Core().V1().Pods()
	if !pods.Informer().HasSynced() {
		return nil, errForwardSync
	}
	return pods.Lister(), nil
}

// podAlive reports whether the exact Pod still exists and can turn ready
// again. Without a filled cache the answer is unknown and counts as alive.
func (m *ClientManager) podAlive(contextName, namespace string, target forwardTarget) bool {
	pods, err := m.forwardPods(contextName)
	if err != nil {
		return true
	}
	pod, err := pods.Pods(namespace).Get(target.name)
	return err == nil && pod.UID == target.uid && pod.DeletionTimestamp == nil &&
		pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed
}

// forwardOwner names what a pinned Pod forward follows. ReplicaSet and
// DaemonSet Pods come back under a new name, so the workload is the stable
// part. Any other Pod returns under its own name, if at all, and a StatefulSet
// replica must not be swapped for a sibling.
func forwardOwner(pod *corev1.Pod) (kind, name string) {
	ref := metav1.GetControllerOf(pod)
	if ref == nil {
		return "Pod", pod.Name
	}
	switch ref.Kind {
	case "DaemonSet":
		return ref.Kind, ref.Name
	case "ReplicaSet":
		// Each rollout makes a new ReplicaSet, named after its parent plus the
		// hash its Pods carry. Reading it here needs no ReplicaSet access.
		for label, parent := range map[string]string{
			"pod-template-hash":          "Deployment",
			"rollouts-pod-template-hash": "Rollout",
		} {
			if hash := pod.Labels[label]; hash != "" {
				if name, ok := strings.CutSuffix(ref.Name, "-"+hash); ok {
					return parent, name
				}
			}
		}
		return ref.Kind, ref.Name
	}
	return "Pod", pod.Name
}

func (m *ClientManager) ownedForwardTargets(contextName, namespace, kind, name string, port uint16) ([]forwardTarget, error) {
	lister, err := m.forwardPods(contextName)
	if err != nil {
		return nil, err
	}
	pods, err := lister.Pods(namespace).List(labels.Everything())
	if err != nil {
		return nil, err
	}
	targets := []forwardTarget{}
	for _, pod := range pods {
		if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
			continue
		}
		// A forward to one named Pod also serves for debugging an unready one.
		if kind != "Pod" && !podReady(pod) {
			continue
		}
		if ownerKind, owner := forwardOwner(pod); ownerKind == kind && owner == name {
			targets = append(targets, forwardTarget{pod.Name, pod.UID, port})
		}
	}
	if len(targets) == 0 {
		state := "ready Pod for"
		if kind == "Pod" {
			state = "running"
		}
		return nil, fmt.Errorf("no %s %s/%s", state, strings.ToLower(kind), name)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].name < targets[j].name })
	return targets, nil
}

func resolveForwardPorts(svc *corev1.Service, pods []*corev1.Pod) ([]forwardPort, error) {
	ports := []forwardPort{}
	for _, p := range svc.Spec.Ports {
		if p.Protocol != "" && p.Protocol != corev1.ProtocolTCP {
			continue
		}
		target := p.TargetPort
		// Headless Services have no virtual IP translating the Service port.
		if svc.Spec.ClusterIP == corev1.ClusterIPNone || target == (intstr.IntOrString{}) {
			target = intstr.FromInt32(p.Port)
		}
		option := forwardPort{ServiceForwardPort: ServiceForwardPort{Name: p.Name, Port: p.Port, Target: target.String(), Protocol: forwardProtocol(p)}}
		option.TLSRequired = p.AppProtocol != nil && option.Protocol == "https"
		for _, pod := range pods {
			if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || !podReady(pod) {
				continue
			}
			port := podTargetPort(pod, target)
			if port > 0 && port <= 65535 {
				option.targets = append(option.targets, forwardTarget{pod.Name, pod.UID, uint16(port)})
			}
		}
		sort.Slice(option.targets, func(i, j int) bool { return option.targets[i].name < option.targets[j].name })
		option.Ready = len(option.targets)
		ports = append(ports, option)
	}
	if len(ports) == 0 {
		return nil, fmt.Errorf("this Service has no TCP ports")
	}
	return ports, nil
}

func podTargetPort(pod *corev1.Pod, target intstr.IntOrString) int32 {
	if target.Type == intstr.Int {
		return target.IntVal
	}
	for i, containers := range [][]corev1.Container{pod.Spec.Containers, pod.Spec.InitContainers} {
		for _, c := range containers {
			if i == 1 && (c.RestartPolicy == nil || *c.RestartPolicy != corev1.ContainerRestartPolicyAlways) {
				continue
			}
			for _, port := range c.Ports {
				if port.Name == target.StrVal && (port.Protocol == "" || port.Protocol == corev1.ProtocolTCP) {
					return port.ContainerPort
				}
			}
		}
	}
	return 0
}

func forwardProtocol(p corev1.ServicePort) string {
	if p.AppProtocol != nil {
		switch strings.ToLower(*p.AppProtocol) {
		case "https", "kubernetes.io/wss":
			return "https"
		case "http", "kubernetes.io/ws":
			return "http"
		default:
			return "tcp"
		}
	}
	// A loose port name (e.g. "http" on a Redis chart) is a weak hint.
	switch p.Port {
	case 3306, 5432, 6379, 27017:
		return "tcp"
	}
	for _, label := range []string{p.Name, p.TargetPort.StrVal} {
		prefix, _, _ := strings.Cut(strings.ToLower(label), "-")
		if prefix == "https" || prefix == "tls" || prefix == "wss" {
			return "https"
		}
	}
	switch p.Port {
	case 443, 8443:
		return "https"
	case 80, 8080, 8000, 3000:
		return "http"
	}
	if p.Name == "http" || strings.HasPrefix(p.Name, "http-") || p.TargetPort.StrVal == "http" {
		return "http"
	}
	return "tcp"
}
