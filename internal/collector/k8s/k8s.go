// Package k8s is the Kubernetes collector: Warning events of the incident's
// namespaces, the state of the pods named by the alerts, and the Deployment
// rollouts that happened in the window.
package k8s

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"incidentcopilot/internal/core"
)

const (
	// maxSummary bounds the Summary of every evidence, in bytes.
	maxSummary = 4096
	// maxEvents bounds the Warning events kept per namespace (most recent first).
	maxEvents          = 20
	revisionAnnotation = "deployment.kubernetes.io/revision"
)

// ErrNoCluster means neither the in-cluster configuration nor a kubeconfig is
// available: the collector is not registered.
var ErrNoCluster = errors.New("not running in a cluster and KUBECONFIG is not set")

// NewClient returns a clientset from the in-cluster configuration or, outside
// a cluster, from kubeconfig (the KUBECONFIG value, possibly a path list).
func NewClient(kubeconfig string) (kubernetes.Interface, error) {
	cfg, err := rest.InClusterConfig()
	if errors.Is(err, rest.ErrNotInCluster) {
		if kubeconfig == "" {
			return nil, ErrNoCluster
		}
		rules := &clientcmd.ClientConfigLoadingRules{Precedence: filepath.SplitList(kubeconfig)}
		cfg, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, nil).ClientConfig()
	}
	if err != nil {
		return nil, fmt.Errorf("kubernetes client config: %w", err)
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("kubernetes clientset: %w", err)
	}
	return client, nil
}

// Collector gathers evidence from the Kubernetes API.
type Collector struct {
	Client kubernetes.Interface
}

// Name implements core.Collector.
func (Collector) Name() string { return "kubernetes" }

// target is what the alerts point at in one namespace.
type target struct {
	pods     map[string]bool // pod names
	services map[string]bool // matched against the pods' "app" label
}

// Collect implements core.Collector. Alerts without a namespace label give no
// evidence. A failing API call is reported in the error; evidence gathered by
// the other calls is still returned.
func (c Collector) Collect(ctx context.Context, inc core.Incident, from, to time.Time) ([]core.Evidence, error) {
	targets := map[string]*target{}
	for _, a := range inc.Alerts {
		ns := a.Labels["namespace"]
		if ns == "" {
			continue
		}
		t := targets[ns]
		if t == nil {
			t = &target{pods: map[string]bool{}, services: map[string]bool{}}
			targets[ns] = t
		}
		if p := a.Labels["pod"]; p != "" {
			t.pods[p] = true
		}
		if s := a.Labels["service"]; s != "" {
			t.services[s] = true
		}
	}
	namespaces := make([]string, 0, len(targets))
	for ns := range targets {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)

	var evidence []core.Evidence
	var errs []error
	for _, ns := range namespaces {
		ev, err := c.events(ctx, ns, from, to)
		evidence = append(evidence, ev...)
		errs = append(errs, err)
		ev, err = c.pods(ctx, ns, targets[ns])
		evidence = append(evidence, ev...)
		errs = append(errs, err)
		ev, err = c.rollouts(ctx, ns, from, to)
		evidence = append(evidence, ev...)
		errs = append(errs, err)
	}
	return evidence, errors.Join(errs...)
}

func (c Collector) events(ctx context.Context, ns string, from, to time.Time) ([]core.Evidence, error) {
	list, err := c.Client.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: "type=" + corev1.EventTypeWarning})
	if err != nil {
		return nil, fmt.Errorf("list events in namespace %s: %w", ns, err)
	}
	var kept []corev1.Event
	for _, e := range list.Items {
		if t := eventTime(e); e.Type == corev1.EventTypeWarning && !t.Before(from) && !t.After(to) {
			kept = append(kept, e)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return eventTime(kept[i]).After(eventTime(kept[j])) })
	if len(kept) > maxEvents {
		kept = kept[:maxEvents]
	}
	evidence := make([]core.Evidence, 0, len(kept))
	for _, e := range kept {
		obj := strings.ToLower(e.InvolvedObject.Kind) + "/" + e.InvolvedObject.Name
		count := e.Count
		if e.Series != nil && e.Series.Count > count {
			count = e.Series.Count // events.k8s.io/v1 writers count repetitions here
		}
		if count == 0 {
			count = 1
		}
		evidence = append(evidence, core.Evidence{
			Source:    core.SourceKubernetes,
			Kind:      "k8s_event",
			Title:     fmt.Sprintf("Warning %s on %s/%s", e.Reason, ns, obj),
			Timestamp: eventTime(e),
			Summary: truncate(fmt.Sprintf("%s Warning %s on %s in namespace %s (seen %d times): %s",
				utc(eventTime(e)), e.Reason, obj, ns, count, strings.TrimSpace(e.Message))),
		})
	}
	return evidence, nil
}

// eventTime is when the event was last seen.
func eventTime(e corev1.Event) time.Time {
	switch {
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case e.Series != nil && !e.Series.LastObservedTime.IsZero():
		return e.Series.LastObservedTime.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	case !e.FirstTimestamp.IsZero():
		return e.FirstTimestamp.Time
	}
	return e.CreationTimestamp.Time
}

func (c Collector) pods(ctx context.Context, ns string, t *target) ([]core.Evidence, error) {
	if len(t.pods) == 0 && len(t.services) == 0 {
		return nil, nil
	}
	list, err := c.Client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list pods in namespace %s: %w", ns, err)
	}
	var evidence []core.Evidence
	for _, p := range list.Items {
		if !t.pods[p.Name] && !t.services[p.Labels["app"]] {
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Pod %s/%s phase %s.", ns, p.Name, p.Status.Phase)
		ts := p.CreationTimestamp.Time
		if p.Status.StartTime != nil {
			ts = p.Status.StartTime.Time
		}
		for _, cs := range p.Status.InitContainerStatuses {
			ts = writeContainer(&b, "Init container", cs, ts)
		}
		for _, cs := range p.Status.ContainerStatuses {
			ts = writeContainer(&b, "Container", cs, ts)
		}
		evidence = append(evidence, core.Evidence{
			Source:    core.SourceKubernetes,
			Kind:      "pod_status",
			Title:     fmt.Sprintf("Pod %s/%s status", ns, p.Name),
			Timestamp: ts,
			Summary:   truncate(b.String()),
		})
	}
	return evidence, nil
}

// writeContainer renders one container status: the current state, then the
// previous termination. It returns ts moved to the latest termination seen.
func writeContainer(b *strings.Builder, label string, cs corev1.ContainerStatus, ts time.Time) time.Time {
	fmt.Fprintf(b, "\n%s %s: %d restarts", label, cs.Name, cs.RestartCount)
	if w := cs.State.Waiting; w != nil {
		fmt.Fprintf(b, ", waiting (%s)", w.Reason)
	}
	for _, term := range []struct {
		what string
		t    *corev1.ContainerStateTerminated
	}{{"terminated", cs.State.Terminated}, {"previously terminated", cs.LastTerminationState.Terminated}} {
		if term.t == nil {
			continue
		}
		fmt.Fprintf(b, ", %s at %s reason %s exit code %d", term.what, utc(term.t.FinishedAt.Time), term.t.Reason, term.t.ExitCode)
		if term.t.FinishedAt.After(ts) {
			ts = term.t.FinishedAt.Time
		}
	}
	b.WriteString(".")
	return ts
}

// rollouts reports the ReplicaSets created by a Deployment in the window: each
// one is a new rollout of that Deployment. A rollback reuses an older
// ReplicaSet and is therefore not reported.
func (c Collector) rollouts(ctx context.Context, ns string, from, to time.Time) ([]core.Evidence, error) {
	list, err := c.Client.AppsV1().ReplicaSets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list replicasets in namespace %s: %w", ns, err)
	}
	var evidence []core.Evidence
	for _, rs := range list.Items {
		created := rs.CreationTimestamp.Time
		owner := metav1.GetControllerOf(&rs)
		if owner == nil || owner.Kind != "Deployment" || created.Before(from) || created.After(to) {
			continue
		}
		var images []string
		for _, ctr := range rs.Spec.Template.Spec.Containers {
			images = append(images, ctr.Name+"="+ctr.Image)
		}
		evidence = append(evidence, core.Evidence{
			Source:    core.SourceKubernetes,
			Kind:      "rollout",
			Title:     fmt.Sprintf("Rollout of deployment %s/%s", ns, owner.Name),
			Timestamp: created,
			Summary: truncate(fmt.Sprintf("%s Deployment %s/%s rolled out revision %s (ReplicaSet %s), images: %s.",
				utc(created), ns, owner.Name, rs.Annotations[revisionAnnotation], rs.Name, strings.Join(images, ", "))),
		})
	}
	return evidence, nil
}

func utc(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// truncate cuts s to at most maxSummary bytes without splitting a rune.
func truncate(s string) string {
	if len(s) <= maxSummary {
		return s
	}
	const marker = "…"
	s = s[:maxSummary-len(marker)]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + marker
}
