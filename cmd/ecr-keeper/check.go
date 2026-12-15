package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/iasonS/ecr-keeper/internal/check"
)

// checkTimeout leaves room for waiting on another caller's preview.
const checkTimeout = 10 * time.Minute

func runCheck(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	policyFile := flags.String("policy", "", "file with a lifecycle policy to test instead of the one each repository has")
	repository := flags.String("repository", "", "check only this ECR repository")
	oldVersions := flags.Bool("old-versions", false, "also list the old versions that can no longer be rolled back to")
	if err := parseFlags(flags, args); err != nil {
		return err
	}

	policy := ""
	if *policyFile != "" {
		text, err := os.ReadFile(*policyFile)
		if err != nil {
			return err
		}
		policy = string(text)
		if policy == "" {
			return fmt.Errorf("the policy file %s is empty", *policyFile)
		}
	}

	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	cluster, ecr, err := connect(ctx)
	if err != nil {
		return err
	}
	checker := &check.Checker{Cluster: cluster, Registry: ecr, Policy: policy, Repository: *repository}
	report, err := checker.Run(ctx)
	if err != nil {
		return err
	}
	report.Print(os.Stdout, *oldVersions)

	if len(report.Failures) > 0 {
		return fmt.Errorf("%d repositories could not be checked in full", len(report.Failures))
	}
	if *repository != "" && report.Repositories == 0 {
		return errors.New("the cluster uses no image of the repository " + *repository)
	}
	if report.AtRisk() > 0 {
		return errAtRisk
	}
	return nil
}
