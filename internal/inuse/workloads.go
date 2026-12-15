package inuse

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/iasonS/ecr-keeper/internal/images"
)

// Need says why a cluster needs an image. A lower value is more urgent.
type Need int

const (
	Running   Need = iota // a pod runs it now
	Scheduled             // a workload starts its next pod from it, such as a CronJob
	Rollback              // only an older version of a Deployment uses it
)

func (n Need) String() string {
	return [...]string{"running", "scheduled", "rollback"}[n]
}

// Use is one place in the cluster that needs an image.
type Use struct {
	Ref  images.Ref
	Need Need
	By   string // for example "cronjob web/report"
}

// All returns every ECR image the cluster needs: what its pods run, what its workloads start
// next and what a Deployment can roll back to.
func (l *Lister) All(ctx context.Context) ([]Use, error) {
	lists := []func(context.Context) ([]Use, error){
		l.pods, l.deployments, l.statefulSets, l.daemonSets, l.cronJobs, l.oldVersions,
	}
	var all []Use
	for _, list := range lists {
		uses, err := list(ctx)
		if err != nil {
			return nil, err
		}
		all = append(all, uses...)
	}
	return all, nil
}

func (l *Lister) deployments(ctx context.Context) ([]Use, error) {
	found, err := l.Client.AppsV1().Deployments(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var uses []Use
	for _, item := range found.Items {
		uses = append(uses, fromTemplate(item.Spec.Template, Scheduled, "deployment", item.ObjectMeta)...)
	}
	return uses, nil
}

func (l *Lister) statefulSets(ctx context.Context) ([]Use, error) {
	found, err := l.Client.AppsV1().StatefulSets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var uses []Use
	for _, item := range found.Items {
		uses = append(uses, fromTemplate(item.Spec.Template, Scheduled, "statefulset", item.ObjectMeta)...)
	}
	return uses, nil
}

func (l *Lister) daemonSets(ctx context.Context) ([]Use, error) {
	found, err := l.Client.AppsV1().DaemonSets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var uses []Use
	for _, item := range found.Items {
		uses = append(uses, fromTemplate(item.Spec.Template, Scheduled, "daemonset", item.ObjectMeta)...)
	}
	return uses, nil
}

func (l *Lister) cronJobs(ctx context.Context) ([]Use, error) {
	found, err := l.Client.BatchV1().CronJobs(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var uses []Use
	for _, item := range found.Items {
		uses = append(uses, fromTemplate(item.Spec.JobTemplate.Spec.Template, Scheduled, "cronjob", item.ObjectMeta)...)
	}
	return uses, nil
}

// oldVersions reads ReplicaSets: a Deployment keeps one for each version it can roll back to.
// The current version's ReplicaSet is in the list too; its image is also listed with a more
// urgent need, and that one counts.
func (l *Lister) oldVersions(ctx context.Context) ([]Use, error) {
	found, err := l.Client.AppsV1().ReplicaSets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var uses []Use
	for _, item := range found.Items {
		uses = append(uses, fromTemplate(item.Spec.Template, Rollback, "replicaset", item.ObjectMeta)...)
	}
	return uses, nil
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
