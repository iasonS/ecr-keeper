// Package inuse lists the ECR images a cluster runs, or would need to run again.
package inuse

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/pager"

	"github.com/iasonS/ecr-keeper/internal/images"
)

// Use is one place in the cluster that needs an image.
type Use struct {
	Ref  images.Ref
	Need Need
	By   string // for example "cronjob web/report"
}

// Lister reads pods and workloads from every namespace.
type Lister struct {
	Client kubernetes.Interface
}

type listFunc func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error)

// All returns every ECR image the cluster needs: what its pods run, what its workloads start
// next and what a Deployment can roll back to.
func (l *Lister) All(ctx context.Context) ([]Use, error) {
	apps := l.Client.AppsV1()
	return usesFrom(ctx,
		l.listPods,
		func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			return apps.Deployments(metav1.NamespaceAll).List(ctx, options)
		},
		func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			return apps.StatefulSets(metav1.NamespaceAll).List(ctx, options)
		},
		func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			return apps.DaemonSets(metav1.NamespaceAll).List(ctx, options)
		},
		func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			return l.Client.BatchV1().CronJobs(metav1.NamespaceAll).List(ctx, options)
		},
		func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			return apps.ReplicaSets(metav1.NamespaceAll).List(ctx, options)
		},
	)
}

// Running returns the ECR images of all pods that have not finished or been deleted. A
// container whose image is not pulled yet is left out.
func (l *Lister) Running(ctx context.Context) ([]images.Ref, error) {
	uses, err := usesFrom(ctx, l.listPods)
	if err != nil {
		return nil, err
	}
	var refs []images.Ref
	for _, use := range uses {
		if use.Ref.Digest != "" {
			refs = append(refs, use.Ref)
		}
	}
	return refs, nil
}

func (l *Lister) listPods(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
	return l.Client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, options)
}

// usesFrom reads each list in pages, so that a large cluster is never in memory at once.
func usesFrom(ctx context.Context, lists ...listFunc) ([]Use, error) {
	var all []Use
	for _, list := range lists {
		err := pager.New(pager.ListPageFunc(list)).EachListItem(ctx, metav1.ListOptions{}, func(item runtime.Object) error {
			all = append(all, usesOf(item)...)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return all, nil
}

// usesOf returns the images one object needs. A Deployment keeps a ReplicaSet for each version
// it can roll back to. The current version has one too; its image is also listed with a more
// urgent need, and that one counts.
func usesOf(object runtime.Object) []Use {
	switch item := object.(type) {
	case *corev1.Pod:
		return fromPod(item)
	case *appsv1.Deployment:
		return fromTemplate(item.Spec.Template, Scheduled, "deployment", item.ObjectMeta)
	case *appsv1.StatefulSet:
		return fromTemplate(item.Spec.Template, Scheduled, "statefulset", item.ObjectMeta)
	case *appsv1.DaemonSet:
		return fromTemplate(item.Spec.Template, Scheduled, "daemonset", item.ObjectMeta)
	case *batchv1.CronJob:
		return fromTemplate(item.Spec.JobTemplate.Spec.Template, Scheduled, "cronjob", item.ObjectMeta)
	case *appsv1.ReplicaSet:
		return fromTemplate(item.Spec.Template, Rollback, "replicaset", item.ObjectMeta)
	default:
		return nil
	}
}

func fromTemplate(template corev1.PodTemplateSpec, need Need, kind string, owner metav1.ObjectMeta) []Use {
	var uses []Use
	for _, container := range containers(template.Spec) {
		if ref, found := images.ParseName(container.Image); found {
			uses = append(uses, Use{Ref: ref, Need: need, By: kind + " " + owner.Namespace + "/" + owner.Name})
		}
	}
	return uses
}

func fromPod(pod *corev1.Pod) []Use {
	finished := pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
	if finished || pod.DeletionTimestamp != nil {
		return nil
	}
	var uses []Use
	imageIDs := imageIDsByContainer(pod.Status)
	for _, container := range containers(pod.Spec) {
		if ref, found := images.ParseContainer(container.Image, imageIDs[container.Name]); found {
			uses = append(uses, Use{Ref: ref, Need: Running, By: "pod " + pod.Namespace + "/" + pod.Name})
		}
	}
	return uses
}

func containers(spec corev1.PodSpec) []corev1.Container {
	var all []corev1.Container
	all = append(all, spec.InitContainers...)
	return append(all, spec.Containers...)
}

// imageIDsByContainer maps a container's name to the image it really runs. Container names
// are unique in a pod, init containers included.
func imageIDsByContainer(status corev1.PodStatus) map[string]string {
	ids := map[string]string{}
	for _, container := range status.InitContainerStatuses {
		ids[container.Name] = container.ImageID
	}
	for _, container := range status.ContainerStatuses {
		ids[container.Name] = container.ImageID
	}
	return ids
}
