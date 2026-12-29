package suite

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"

	"github.com/ipaqsa/kube2e/internal/engine/step"
	"github.com/ipaqsa/kube2e/internal/kube"
)

// newReadService serves discovery, list and get requests and counts alert polls.
func newReadService(t *testing.T) (*kube.Service, *atomic.Int32) {
	t.Helper()

	var polls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		var body string

		switch r.URL.Path {
		case "/api":
			body = `{"kind":"APIVersions","versions":["v1"]}`
		case "/apis":
			body = `{"kind":"APIGroupList","groups":[{"name":"deckhouse.io","versions":[{"groupVersion":"deckhouse.io/v1alpha1","version":"v1alpha1"}]}]}`
		case "/apis/deckhouse.io/v1alpha1":
			body = `{"kind":"APIResourceList","groupVersion":"deckhouse.io/v1alpha1","resources":[{"name":"alerts","kind":"Alert","namespaced":true}]}`
		case "/api/v1":
			body = `{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"pods","kind":"Pod","namespaced":true},{"name":"nodes","kind":"Node","namespaced":false}]}`
		case "/apis/deckhouse.io/v1alpha1/namespaces/d8-monitoring/alerts":
			var items string

			switch polls.Add(1) {
			case 1:
				items = "[]"
			case 2:
				items = `[{"metadata":{"name":"uid-12"},"spec":{"name":"OtherAlert"}}]`
			default:
				items = `[{"metadata":{"name":"uid-42"},"spec":{"name":"D8NodeNotReady"}}]`
			}

			body = fmt.Sprintf(`{"apiVersion":"deckhouse.io/v1alpha1","kind":"AlertList","items":%s}`, items)
		case "/api/v1/nodes":
			body = `{"apiVersion":"v1","kind":"NodeList","items":[]}`
		case "/api/v1/namespaces/fallback/pods/nginx":
			body = `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"nginx"},"status":{"phase":"Running"}}`
		case "/api/v1/namespaces/denied/pods":
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		case "/api/v1/pods":
			if r.URL.Query().Get("labelSelector") != "app=nginx" {
				t.Errorf("unexpected query %s", r.URL.RawQuery)
			}

			body = `{"apiVersion":"v1","kind":"PodList","items":[{},{},{}]}`
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)

			return
		}

		if _, writeErr := w.Write([]byte(body)); writeErr != nil {
			t.Error(writeErr)
		}
	}))
	t.Cleanup(server.Close)
	svc, err := kube.New(&rest.Config{Host: server.URL}, slog.Default(), kube.WithNamespace("fallback"))
	require.NoError(t, err)

	return svc, &polls
}

// TestListTargets runs both actions against a Kubernetes API stub without object templates.
func TestListTargets(t *testing.T) {
	t.Parallel()

	tc, err := parseCaseFile("../../../schemas/testdata/valid/list-target.yaml")
	require.NoError(t, err)
	svc, polls := newReadService(t)
	tc.Steps[0].Wait.Interval.Duration = time.Millisecond
	tc.Steps[0].Wait.Timeout.Duration = 2 * time.Second

	for _, st := range tc.Steps {
		_, err = step.Run(t.Context(), &step.Config{Kube: svc, Step: st, Logger: slog.Default()})
		require.NoError(t, err)
	}

	require.EqualValues(t, 3, polls.Load())

	polls.Store(0)

	tc.Steps[0].Wait.Conditions = nil
	_, err = step.Run(t.Context(), &step.Config{Kube: svc, Step: tc.Steps[0], Logger: slog.Default()})
	require.NoError(t, err)
	require.EqualValues(t, 2, polls.Load())
}

// TestReadScope checks cluster scope, API failures and namespace fallback for a named object.
func TestReadScope(t *testing.T) {
	t.Parallel()
	svc, _ := newReadService(t)
	nodes := kube.ReadTarget{APIVersion: "v1", Kind: "Node"}
	require.NoError(t, svc.CheckTarget(t.Context(), nodes, []string{".items == []"}))
	nodes.Namespace = "invalid"
	require.ErrorContains(t, svc.CheckTarget(t.Context(), nodes, nil), "cluster-scoped")

	denied := kube.ReadTarget{APIVersion: "v1", Kind: "Pod", Namespace: "denied"}
	require.ErrorContains(t, svc.WaitTarget(t.Context(), denied, kube.WithWaitTimeout(time.Second)), "list Pod")

	pod := new(unstructured.Unstructured)
	pod.SetGroupVersionKind(schema.GroupVersionKind{Version: "v1", Kind: "Pod"})
	pod.SetName("nginx")

	conditions := []string{`.status.phase == "Running"`}
	require.NoError(t, svc.Wait(t.Context(), pod, kube.WithWaitConditions(conditions), kube.WithWaitTimeout(time.Second)))
	require.NoError(t, svc.Check(t.Context(), pod, conditions))
}

// TestMixedTarget rejects a list combined with a template reference during case loading.
func TestMixedTarget(t *testing.T) {
	t.Parallel()

	_, err := parseCaseFile("../../../schemas/testdata/invalid/mixed-target.yaml")
	require.ErrorContains(t, err, "must not be set together")
}

// TestCheckListRetry verifies that a failed condition causes another LIST on retry.
func TestCheckListRetry(t *testing.T) {
	t.Parallel()

	svc, polls := newReadService(t)
	target := kube.ReadTarget{APIVersion: "deckhouse.io/v1alpha1", Kind: "Alert", Namespace: "d8-monitoring"}
	conditions := []string{`any(.items[]; .spec.name == "D8NodeNotReady")`}

	require.NoError(t, svc.CheckTarget(t.Context(), target, conditions, kube.WithCheckRetry(3, 0)))
	require.EqualValues(t, 3, polls.Load())
}

// TestReadTargetRequiresAPIVersion rejects pod selectors without a resource version.
func TestReadTargetRequiresAPIVersion(t *testing.T) {
	t.Parallel()

	tc, err := parseCaseFile("../../../schemas/testdata/valid/list-target.yaml")
	require.NoError(t, err)

	tc.Steps[1].Assert.Target.APIVersion = ""
	require.ErrorContains(t, caseValidator.Struct(tc), "assert.target.apiVersion")
}

// TestEmptyListNamespace prevents an explicitly empty namespace from broadening the query.
func TestEmptyListNamespace(t *testing.T) {
	t.Parallel()

	_, err := parseCaseFile("../../../schemas/testdata/invalid/empty-list-namespace.yaml")
	require.ErrorContains(t, err, "namespace")
}
