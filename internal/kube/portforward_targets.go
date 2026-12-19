package kube

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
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
	pf := w.factoryFor("Pod")
	if pf == nil {
		return nil, errKindNoAccess("Pod")
	}
	services, pods := sf.Core().V1().Services(), pf.Core().V1().Pods()
	// A replacement watcher starts with empty caches. Its post-sync touches
	// will refresh the route again, even when the initial LIST is empty.
	if !services.Informer().HasSynced() || !pods.Informer().HasSynced() {
		return nil, errForwardSync
	}
	svc, err := services.Lister().Services(namespace).Get(name)
	if err != nil {
		return nil, err
	}
	if len(svc.Spec.Selector) == 0 || svc.Spec.Type == corev1.ServiceTypeExternalName {
		return nil, fmt.Errorf("cannot forward a Service without a Pod selector")
	}
	matches, err := pods.Lister().Pods(namespace).List(labels.SelectorFromSet(svc.Spec.Selector))
	if err != nil {
		return nil, err
	}
	return resolveForwardPorts(svc, matches)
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
