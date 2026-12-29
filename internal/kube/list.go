package kube

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/pager"
)

// each calls do for all objects of a list, which it reads in pages of 500. It fails
// if it could not read all of them. Keep only what you need of an object: a VM has
// many kilobytes, and the controller has to look at thousands in little memory.
func (c *Cluster) each(ctx context.Context, resource schema.GroupVersionResource, opts metav1.ListOptions, do func(*unstructured.Unstructured) error) error {
	list := func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
		return c.dyn.Resource(resource).Namespace(c.ns).List(ctx, opts)
	}
	p := pager.New(list)
	p.PageBufferSize = 0
	return p.EachListItem(ctx, opts, func(o runtime.Object) error { return do(o.(*unstructured.Unstructured)) })
}
