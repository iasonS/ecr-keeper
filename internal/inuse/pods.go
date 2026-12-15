// Package inuse lists the ECR images a cluster runs, or would need to run again.
package inuse

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/iasonS/ecr-keeper/internal/images"
)

// Lister reads pods and workloads from every namespace.
type Lister struct {
	Client kubernetes.Interface
}

// Running returns the ECR images of all pods that have not finished or been deleted. A
// container whose image is not pulled yet is left out.
func (l *Lister) Running(ctx context.Context) ([]images.Ref, error) {
	uses, err := l.pods(ctx)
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

func (l *Lister) pods(ctx context.Context) ([]Use, error) {
	pods, err := l.Client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	var uses []Use
	for _, pod := range pods.Items {
		finished := pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
		if finished || pod.DeletionTimestamp != nil {
			continue
		}
		imageIDs := imageIDsByContainer(pod.Status)
		for _, container := range containers(pod.Spec) {
			if ref, found := images.ParseContainer(container.Image, imageIDs[container.Name]); found {
				uses = append(uses, Use{Ref: ref, Need: Running, By: "pod " + pod.Namespace + "/" + pod.Name})
			}
		}
	}
	return uses, nil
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
