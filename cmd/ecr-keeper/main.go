// ecr-keeper finds the images a Kubernetes cluster still needs that ECR is about to delete.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/aws/aws-sdk-go-v2/config"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/iasonS/ecr-keeper/internal/inuse"
	"github.com/iasonS/ecr-keeper/internal/registry"
)

const usageText = `Usage: ecr-keeper <command> [flags]

  check   list the images this cluster needs that ECR lost or is about to delete, once
  watch   repeat the check and publish the result as Prometheus metrics
  tag     mark running images with an extra tag, so a lifecycle rule can keep them

check and watch change no image. tag changes tags in ECR, and only with --mode apply.
ecr-keeper <command> --help shows the flags.
`

// version is set when a release is built.
var version = "dev"

// errAtRisk makes check exit with 2, so a script can tell it from a failure.
var errAtRisk = errors.New("images at risk")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	err := run(ctx, os.Args[1:])
	if errors.Is(err, errAtRisk) {
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ecr-keeper:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("no command given\n\n" + usageText)
	}
	switch args[0] {
	case "check":
		return runCheck(ctx, args[1:])
	case "watch":
		return runWatch(ctx, args[1:])
	case "tag":
		return runTag(ctx, args[1:])
	case "version", "--version":
		fmt.Println(version)
		return nil
	case "help", "--help", "-h":
		fmt.Print(usageText)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usageText)
}

// connect uses the pod's service account in a cluster and the current kubeconfig context
// outside one, with the default AWS credentials.
func connect(ctx context.Context) (*inuse.Lister, *registry.ECR, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	kubeConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, nil).ClientConfig()
	if err != nil {
		return nil, nil, err
	}
	kube, err := kubernetes.NewForConfig(kubeConfig)
	if err != nil {
		return nil, nil, err
	}
	awsConfig, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, nil, err
	}
	return &inuse.Lister{Client: kube}, &registry.ECR{Config: awsConfig}, nil
}
