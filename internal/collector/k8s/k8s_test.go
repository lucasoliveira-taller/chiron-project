package k8s

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"incidentcopilot/internal/core"
)

var (
	from = time.Date(2026, 12, 16, 13, 45, 0, 0, time.UTC)
	to   = time.Date(2026, 12, 16, 14, 10, 0, 0, time.UTC)
	in   = time.Date(2026, 12, 16, 13, 58, 30, 0, time.UTC) // inside the window
	out  = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)   // before the window
)

func incident(labels map[string]string) core.Incident {
	return core.Incident{ID: "inc1", Alerts: []core.Alert{{Labels: labels}}}
}

func event(name, ns, typ, reason, msg string, at time.Time) *corev1.Event {
	return &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: name, Namespace: ns},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "checkout-abc", Namespace: ns},
		Type:           typ, Reason: reason, Message: msg, Count: 2,
		LastTimestamp: metav1.NewTime(at),
	}
}

func oomPod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "checkout-abc", Namespace: "demo", Labels: map[string]string{"app": "checkout"}},
		Status: corev1.PodStatus{
			Phase:     corev1.PodRunning,
			StartTime: &metav1.Time{Time: out},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "checkout", RestartCount: 3,
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.NewTime(in),
				}},
			}},
		},
	}
}

func replicaSet(name, revision, image string, created time.Time) *appsv1.ReplicaSet {
	isController := true
	return &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "demo", CreationTimestamp: metav1.NewTime(created),
			Annotations:     map[string]string{revisionAnnotation: revision},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "checkout", Controller: &isController}},
		},
		Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "checkout", Image: image}},
		}}},
	}
}

func titles(ev []core.Evidence) []string {
	var out []string
	for _, e := range ev {
		out = append(out, e.Kind+" | "+e.Title)
	}
	return out
}

func find(ev []core.Evidence, kind, title string) (core.Evidence, bool) {
	for _, e := range ev {
		if e.Kind == kind && e.Title == title {
			return e, true
		}
	}
	return core.Evidence{}, false
}

func TestCollect(t *testing.T) {
	type want struct {
		kind, title string
		summary     []string // substrings of the summary
		timestamp   time.Time
	}
	tests := []struct {
		name    string
		labels  map[string]string
		objects []runtime.Object
		want    []want
	}{
		{
			name:   "OOMKilled pod and OOMKilling event",
			labels: map[string]string{"namespace": "demo", "pod": "checkout-abc"},
			objects: []runtime.Object{
				oomPod(),
				event("e1", "demo", corev1.EventTypeWarning, "OOMKilling", "Memory cgroup out of memory: Killed process 1 (checkout)", in),
			},
			want: []want{
				{"k8s_event", "Warning OOMKilling on demo/pod/checkout-abc", []string{"2026-12-16T13:58:30Z", "OOMKilling", "seen 2 times", "out of memory"}, in},
				{"pod_status", "Pod demo/checkout-abc status", []string{"3 restarts", "CrashLoopBackOff", "OOMKilled", "exit code 137", "2026-12-16T13:58:30Z"}, in},
			},
		},
		{
			name:   "pods matched by service label",
			labels: map[string]string{"namespace": "demo", "service": "checkout"},
			objects: []runtime.Object{
				oomPod(),
				&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "demo", Labels: map[string]string{"app": "other"}}},
			},
			want: []want{{"pod_status", "Pod demo/checkout-abc status", []string{"OOMKilled"}, in}},
		},
		{
			name:   "events outside the window, of other namespaces or not Warning are left out",
			labels: map[string]string{"namespace": "demo"},
			objects: []runtime.Object{
				event("old", "demo", corev1.EventTypeWarning, "BackOff", "old", out),
				event("elsewhere", "prod", corev1.EventTypeWarning, "FailedScheduling", "elsewhere", in),
				event("normal", "demo", corev1.EventTypeNormal, "Pulled", "normal", in),
				event("kill", "demo", corev1.EventTypeWarning, "Killing", "kept", in),
			},
			want: []want{{"k8s_event", "Warning Killing on demo/pod/checkout-abc", []string{"kept"}, in}},
		},
		{
			name:   "events at the window bounds are kept",
			labels: map[string]string{"namespace": "demo"},
			objects: []runtime.Object{
				event("at-from", "demo", corev1.EventTypeWarning, "BackOff", "from", from),
				event("at-to", "demo", corev1.EventTypeWarning, "Unhealthy", "to", to),
			},
			want: []want{
				{"k8s_event", "Warning BackOff on demo/pod/checkout-abc", []string{"from"}, from},
				{"k8s_event", "Warning Unhealthy on demo/pod/checkout-abc", []string{"to"}, to},
			},
		},
		{
			name:   "events.k8s.io series: last observation and count",
			labels: map[string]string{"namespace": "demo"},
			objects: []runtime.Object{&corev1.Event{
				ObjectMeta:     metav1.ObjectMeta{Name: "series", Namespace: "demo"},
				InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "checkout-abc"},
				Type:           corev1.EventTypeWarning, Reason: "BackOff", Message: "restarting",
				EventTime: metav1.NewMicroTime(out), // first occurrence, before the window
				Series:    &corev1.EventSeries{Count: 7, LastObservedTime: metav1.NewMicroTime(in)},
			}},
			want: []want{{"k8s_event", "Warning BackOff on demo/pod/checkout-abc", []string{"seen 7 times", "2026-12-16T13:58:30Z"}, in}},
		},
		{
			name:   "rollout inside the window is evidence, outside is not",
			labels: map[string]string{"namespace": "demo"},
			objects: []runtime.Object{
				replicaSet("checkout-old", "1", "checkout:v1", out),
				replicaSet("checkout-new", "2", "checkout:v2", in),
			},
			want: []want{{"rollout", "Rollout of deployment demo/checkout", []string{"2026-12-16T13:58:30Z", "revision 2", "checkout-new", "checkout=checkout:v2"}, in}},
		},
		{
			name:    "alerts without namespace give no evidence",
			labels:  map[string]string{"alertname": "NodeDown"},
			objects: []runtime.Object{event("e1", "demo", corev1.EventTypeWarning, "BackOff", "x", in)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Collector{Client: fake.NewClientset(tt.objects...)}
			ev, err := c.Collect(context.Background(), incident(tt.labels), from, to)
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if len(ev) != len(tt.want) {
				t.Fatalf("got %d evidence %v, want %d", len(ev), titles(ev), len(tt.want))
			}
			for _, w := range tt.want {
				e, ok := find(ev, w.kind, w.title)
				if !ok {
					t.Fatalf("missing %s %q in %v", w.kind, w.title, titles(ev))
				}
				if e.Source != core.SourceKubernetes {
					t.Errorf("source = %q", e.Source)
				}
				if !e.Timestamp.Equal(w.timestamp) {
					t.Errorf("%s timestamp = %s, want %s", w.title, e.Timestamp, w.timestamp)
				}
				for _, s := range w.summary {
					if !strings.Contains(e.Summary, s) {
						t.Errorf("%s summary %q does not contain %q", w.title, e.Summary, s)
					}
				}
			}
		})
	}
}

func TestCollectAPIErrors(t *testing.T) {
	tests := []struct {
		name     string
		resource string
		err      error
		wantErr  string
		wantKind string // evidence still returned by the other calls
	}{
		{"forbidden events", "events", apierrors.NewForbidden(schema.GroupResource{Resource: "events"}, "", errors.New("no RBAC")), "list events in namespace demo", "pod_status"},
		{"unreachable API on pods", "pods", errors.New("dial tcp: connection refused"), "list pods in namespace demo: dial tcp", "k8s_event"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewClientset(oomPod(), event("e1", "demo", corev1.EventTypeWarning, "OOMKilling", "oom", in))
			client.PrependReactor("list", tt.resource, func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tt.err
			})
			ev, err := Collector{Client: client}.Collect(context.Background(),
				incident(map[string]string{"namespace": "demo", "pod": "checkout-abc"}), from, to)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
			if !errors.Is(err, tt.err) {
				t.Errorf("err does not wrap the API error: %v", err)
			}
			if len(ev) != 1 || ev[0].Kind != tt.wantKind {
				t.Errorf("evidence = %v, want one %s", titles(ev), tt.wantKind)
			}
		})
	}
}

func TestEventsCapped(t *testing.T) {
	var objs []runtime.Object
	for i := range maxEvents + 5 {
		objs = append(objs, event(fmt.Sprintf("e%02d", i), "demo", corev1.EventTypeWarning, fmt.Sprintf("R%02d", i), "x", from.Add(time.Duration(i)*time.Second)))
	}
	ev, err := Collector{Client: fake.NewClientset(objs...)}.Collect(context.Background(), incident(map[string]string{"namespace": "demo"}), from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(ev) != maxEvents {
		t.Fatalf("got %d events, want %d", len(ev), maxEvents)
	}
	oldestKept := from.Add(5 * time.Second)
	for _, e := range ev {
		if e.Timestamp.Before(oldestKept) {
			t.Errorf("kept %s at %s, want only the %d most recent", e.Title, e.Timestamp, maxEvents)
		}
	}
}

func TestSummaryBounded(t *testing.T) {
	long := strings.Repeat("é", 5000)
	c := Collector{Client: fake.NewClientset(event("e1", "demo", corev1.EventTypeWarning, "BackOff", long, in))}
	ev, err := c.Collect(context.Background(), incident(map[string]string{"namespace": "demo"}), from, to)
	if err != nil || len(ev) != 1 {
		t.Fatalf("Collect = %v, %v", titles(ev), err)
	}
	if n := len(ev[0].Summary); n > maxSummary {
		t.Errorf("summary is %d bytes, want <= %d", n, maxSummary)
	}
	if !strings.HasSuffix(ev[0].Summary, "…") {
		t.Errorf("truncated summary has no marker")
	}
}

func TestNewClientOutsideClusterWithoutKubeconfig(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	if _, err := NewClient(""); !errors.Is(err, ErrNoCluster) {
		t.Fatalf("err = %v, want ErrNoCluster", err)
	}
}
