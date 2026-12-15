package inuse

import (
	"context"
	"reflect"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/iasonS/ecr-keeper/internal/images"
)

const (
	registry = "123456789012.dkr.ecr.eu-west-1.amazonaws.com/"
	digest   = "sha256:aaaaaaaaaaaa1111"
)

func named(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Namespace: "web", Name: name}
}

func template(image string) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: registry + image}}}}
}

func pod(name, image, imageID string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: named(name),
		Spec:       template(image).Spec,
		Status: corev1.PodStatus{
			Phase:             phase,
			ContainerStatuses: []corev1.ContainerStatus{{Name: "main", ImageID: imageID}},
		},
	}
}

func TestAllCoversEveryKindOfWorkload(t *testing.T) {
	lister := &Lister{Client: fake.NewClientset(
		pod("api-1", "api:v2", registry+"api@"+digest, corev1.PodRunning),
		&appsv1.Deployment{ObjectMeta: named("api"), Spec: appsv1.DeploymentSpec{Template: template("api:v2")}},
		&appsv1.ReplicaSet{ObjectMeta: named("api-old"), Spec: appsv1.ReplicaSetSpec{Template: template("api:v1")}},
		&appsv1.StatefulSet{ObjectMeta: named("db"), Spec: appsv1.StatefulSetSpec{Template: template("db:v1")}},
		&appsv1.DaemonSet{ObjectMeta: named("agent"), Spec: appsv1.DaemonSetSpec{Template: template("agent:v1")}},
		&batchv1.CronJob{ObjectMeta: named("report"), Spec: batchv1.CronJobSpec{
			JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: template("report:v1")}},
		}},
	)}

	uses, err := lister.All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, use := range uses {
		got = append(got, use.Need.String()+" "+use.Ref.String()+" by "+use.By)
	}
	want := []string{
		"running api:v2 by pod web/api-1",
		"scheduled api:v2 by deployment web/api",
		"scheduled db:v1 by statefulset web/db",
		"scheduled agent:v1 by daemonset web/agent",
		"scheduled report:v1 by cronjob web/report",
		"rollback api:v1 by replicaset web/api-old",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRunningSkipsFinishedDeletedAndUnpulled(t *testing.T) {
	deleted := pod("shuts-down", "old:v1", registry+"old@"+digest, corev1.PodRunning)
	deleted.DeletionTimestamp = &metav1.Time{}
	deleted.Finalizers = []string{"example.com/wait"} // the fake client refuses a deleted object without one
	lister := &Lister{Client: fake.NewClientset(
		deleted,
		pod("runs", "api:v1", registry+"api@"+digest, corev1.PodRunning),
		pod("finished", "job:v1", registry+"job@"+digest, corev1.PodSucceeded),
		pod("cannot-pull", "lost:v1", "", corev1.PodPending),
	)}

	refs, err := lister.Running(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []images.Ref{{
		Repo: images.Repo{Account: "123456789012", Region: "eu-west-1", Name: "api"}, Tag: "v1", Digest: digest,
	}}
	if !reflect.DeepEqual(refs, want) {
		t.Fatalf("got %+v, want %+v", refs, want)
	}

	uses, err := lister.All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(uses, func(use Use) bool { return use.By == "pod web/cannot-pull" }) {
		t.Fatal("a pod that cannot pull its image is missing from All")
	}
}
