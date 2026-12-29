package kube

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	interrors "github.com/ipaqsa/kube2e/internal/errors"
)

// ReadTarget selects one rendered object or a list across the specified namespace or cluster.
type ReadTarget struct {
	Object        client.Object
	APIVersion    string
	Kind          string
	Namespace     string
	LabelSelector string
}

// String describes the resource being checked in logs and timeout errors.
func (t ReadTarget) String() string {
	if t.Object != nil {
		return fmt.Sprintf("%s %q", t.Object.GetObjectKind().GroupVersionKind().Kind, t.Object.GetName())
	}

	return fmt.Sprintf("%s %s list (namespace=%q, selector=%q)", t.APIVersion, t.Kind, t.Namespace, t.LabelSelector)
}

// read fetches a fresh JQ input, preserving an empty list as an empty items array.
func (s *Service) read(ctx context.Context, t ReadTarget) (*unstructured.Unstructured, error) {
	if t.Object != nil {
		if err := s.setNamespace(t.Object); err != nil {
			return nil, fmt.Errorf("set namespace: %w", err)
		}

		live := new(unstructured.Unstructured)
		live.SetGroupVersionKind(t.Object.GetObjectKind().GroupVersionKind())

		if err := s.cli.Get(ctx, client.ObjectKeyFromObject(t.Object), live); err != nil {
			return nil, fmt.Errorf("get object: %w", err)
		}

		return live, nil
	}

	if t.APIVersion == "" || t.Kind == "" {
		return nil, interrors.ErrNilObject
	}

	gv, err := schema.ParseGroupVersion(t.APIVersion)
	if err != nil {
		return nil, fmt.Errorf("parse apiVersion: %w", err)
	}

	if t.Namespace != "" {
		mapping, mappingErr := s.cli.RESTMapper().RESTMapping(gv.WithKind(t.Kind).GroupKind(), gv.Version)
		if mappingErr != nil {
			return nil, fmt.Errorf("resolve scope: %w", mappingErr)
		}

		if mapping.Scope.Name() != meta.RESTScopeNameNamespace {
			return nil, fmt.Errorf("namespace is invalid for cluster-scoped %s", t.Kind)
		}
	}

	list, err := s.list(ctx, gv.WithKind(t.Kind), t.Namespace, t.LabelSelector)
	if err != nil {
		return nil, err
	}

	return &unstructured.Unstructured{Object: list.UnstructuredContent()}, nil
}

// list fetches resources matching the selector in the requested scope.
func (s *Service) list(ctx context.Context, gvk schema.GroupVersionKind, namespace, labelSelector string) (*unstructured.UnstructuredList, error) {
	selector, err := labels.Parse(labelSelector)
	if err != nil {
		return nil, fmt.Errorf("parse label selector '%s': %w", labelSelector, err)
	}

	list := new(unstructured.UnstructuredList)
	list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))

	if err := s.cli.List(ctx, list, client.InNamespace(namespace), client.MatchingLabelsSelector{Selector: selector}); err != nil {
		return nil, fmt.Errorf("list %s by '%s': %w", gvk.Kind, labelSelector, err)
	}

	return list, nil
}
