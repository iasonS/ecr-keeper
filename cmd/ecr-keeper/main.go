// ecr-keeper finds the images a Kubernetes cluster still needs that ECR is about to delete.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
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
	err := run(ctx, os.Args[1:])
	stop()
	code := exitCode(err)
	if code == 1 {
		fmt.Fprintln(os.Stderr, "ecr-keeper:", err)
	}
	os.Exit(code)
}

func exitCode(err error) int {
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errAtRisk):
		return 2
	default:
		return 1
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usageText, "\n")
		return errors.New("no command given")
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
	fmt.Fprint(os.Stderr, usageText, "\n")
	return fmt.Errorf("unknown command %q", args[0])
}

// parseFlags returns a wrong flag as an error, so that it exits with 1 and not with the 2 that
// means images at risk. --help prints the flags and returns flag.ErrHelp.
func parseFlags(flags *flag.FlagSet, args []string) error {
	flags.SetOutput(io.Discard)
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		flags.SetOutput(os.Stdout)
		flags.PrintDefaults()
		return err
	}
	if err != nil {
		return fmt.Errorf("%s: %w", flags.Name(), err)
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("%s: unexpected argument %q", flags.Name(), flags.Arg(0))
	}
	return nil
}

// connect uses the pod's service account in a cluster and the current kubeconfig context
// outside one, with the default AWS credentials.
func connect(ctx context.Context) (*inuse.Lister, *registry.ECR, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	kubeConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, nil).ClientConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("load kubeconfig: %w", err)
	}
	kube, err := kubernetes.NewForConfig(kubeConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("create Kubernetes client: %w", err)
	}
	// One HTTP client for all regions: without it every call opens a connection of its own.
	awsConfig, err := config.LoadDefaultConfig(ctx, config.WithHTTPClient(awshttp.NewBuildableClient()))
	if err != nil {
		return nil, nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	identity, err := sts.NewFromConfig(awsConfig).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return nil, nil, fmt.Errorf("read AWS identity: %w", err)
	}
	return &inuse.Lister{Client: kube}, &registry.ECR{Config: awsConfig, Account: aws.ToString(identity.Account)}, nil
}
