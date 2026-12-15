# ecr-keeper

Warns you before ECR deletes an image your Kubernetes cluster still needs.

ECR lifecycle rules count images and days; they do not know what is deployed. When one deletes
an image that still runs, nothing breaks until a pod moves to another node and cannot pull it.
ecr-keeper compares what the cluster needs with ECR's own preview of what it will delete next.

- [Check once](#check-once)
- [Test a new lifecycle policy](#test-a-new-lifecycle-policy)
- [Watch from the cluster](#watch-from-the-cluster)
- [Let ECR keep running images](#let-ecr-keep-running-images)
- [AWS permissions](#aws-permissions)
- [Limits](#limits)
- [Build and test](#build-and-test)

## Check once

    $ ecr-keeper check
    NEED        IMAGE                    WHAT HAPPENS                     USED BY
    running     lost:v1 (04592b633510)   not in ECR                       pod default/lost-7dfb8f567c-5wr8g
    running     api:v1 (aee1261b179e)    deleted within a day by rule 2   pod default/api-7986d7bc49-d55jv
    scheduled   report:v1                not in ECR                       cronjob default/report
    rollback    web:v0                   not in ECR                       replicaset default/web-766465f7bd

    5 images in 4 repositories: 3 at risk, 1 old versions lost or about to be, 1 kept

It uses the current kubeconfig context and the default AWS credentials, and changes no image.

| Need | Meaning |
| --- | --- |
| `running` | a pod runs the image now |
| `scheduled` | a Deployment, StatefulSet, DaemonSet or CronJob starts its next pod from it |
| `rollback` | only an older version of a Deployment uses it |

Running and scheduled images that ECR does not keep are at risk. The exit code is 0 when
nothing is at risk, 2 when something is, and 1 when the check itself failed, so it can run in a
pipeline.

When ECR loses an image whose tag, such as `prod`, has moved to a newer one, the line says so: a
restarted pod then starts, but with another version than the one that runs now.

## Test a new lifecycle policy

    ecr-keeper check --policy new-policy.json --repository team/api

This shows what the policy would delete before you apply it. Without `--repository` the policy is
tested against every repository the cluster uses.

## Watch from the cluster

    helm install ecr-keeper oci://ghcr.io/iasons/charts/ecr-keeper -n ecr-keeper --create-namespace \
      --set 'watch.serviceAccount.annotations.eks\.amazonaws\.com/role-arn=<role>'

This repeats the check every hour and serves the result on `/metrics`. Set
`serviceMonitor.enabled=true` when you run the Prometheus operator.

| Metric | Meaning |
| --- | --- |
| `ecr_keeper_image_at_risk{account,region,repository,image,status,need}` | 1 for each image at risk |
| `ecr_keeper_images{status,need}` | number of images; `status` is `gone`, `archived`, `expires`, `archives` or `kept` |
| `ecr_keeper_repositories_failed` | repositories the last check could not read in full |
| `ecr_keeper_repositories_skipped` | repositories in other AWS accounts that it may not read |
| `ecr_keeper_last_check_timestamp_seconds` | when the last check finished |

Alert on the first one, and on the check itself not working:

    ecr_keeper_image_at_risk == 1
    ecr_keeper_repositories_failed > 0
    time() - ecr_keeper_last_check_timestamp_seconds > 3 * 3600     # with for: 15m
    absent(ecr_keeper_last_check_timestamp_seconds)                 # with for: 15m

The last two need `for: 15m`: the metric is 0 until the first check is done, and missing while the
pod restarts.

## Let ECR keep running images

If one pipeline does every deploy, tag images there (`prod-<commit>`) and let a lifecycle rule keep
the newest ones. That needs nothing in the cluster, and `check` tells you whether the rule covers
everything that runs.

Otherwise `ecr-keeper tag` can do it from the cluster. It gives every running image an extra tag,
`in-use-<cluster>-<digest>`, and one rule keeps the images with that tag. It is off by default
because it needs permission to push and delete images, and AWS cannot limit that permission to
ecr-keeper's own tags.

    helm upgrade ecr-keeper ... --set tagging.enabled=true --set tagging.cluster=prod   # only logs
    helm upgrade ecr-keeper ... --set tagging.mode=apply                                # writes tags

Put this rule first in the policy of each repository. ECR never lets a lower-priority rule expire an
image whose tags a higher-priority rule matches.

    {
      "rulePriority": 1,
      "description": "keep images that run in a cluster",
      "selection": {
        "tagStatus": "tagged",
        "tagPrefixList": ["in-use-"],
        "countType": "imageCountMoreThan",
        "countNumber": 1000
      },
      "action": { "type": "expire" }
    }

- A tag stays for the grace period (14 days by default) after its image stops running.
- It never removes an image's last tag, because ECR would delete the image with it.
- Only running images get a tag, not those of CronJobs or older versions.
- Last-seen times are kept in memory. After a restart every grace period starts again, and a
  repository with no running image is not looked at until one of its images runs.
- One instance per cluster; several clusters can tag the same repository.

## AWS permissions

| Command | Permissions on the repositories |
| --- | --- |
| `check`, `watch` | `ecr:DescribeImages`, `ecr:StartLifecyclePolicyPreview`, `ecr:GetLifecyclePolicyPreview` |
| `tag` | `ecr:DescribeImages`, `ecr:BatchGetImage`, `ecr:PutImage`, `ecr:BatchDeleteImage` |

AWS classes `StartLifecyclePolicyPreview` as a write action, so a read-only role may lack it. It
starts a dry run and deletes nothing.

## Limits

- Repositories in another AWS account that denies access are skipped and counted, not checked. Every
  EKS cluster has some, because AWS serves the cluster's add-ons from its own registry.
- The preview shows images that already meet a rule. ECR removes them within 24 hours, so the
  warning comes at most a day ahead and sometimes later than that. It does not predict what later
  pushes will push out.
- A Deployment scaled to 0 and a suspended CronJob count as scheduled: they could not start again.
- It sees the images Kubernetes objects name. Images that only Git names, or that a custom resource
  starts pods from later, are not seen until a pod runs.
- StatefulSets and DaemonSets are checked for their current version only, not for older ones.
- ECR holds one preview per repository at a time. ecr-keeper waits up to 5 minutes for another
  caller's preview, and starts over when theirs replaced its own.
- Each check reads all pods and workloads at once. Raise `watch.resources.limits.memory` on a very
  large cluster.

## Build and test

Go runs in Docker for these:

    make build    # bin/ecr-keeper for this machine
    make test     # go vet, go test and helm lint
    make lint     # golangci-lint, with formatting

`make e2e` installs the chart in a throwaway kind cluster and checks the result of all three
commands against a fake ECR API. It needs docker, kind, kubectl, helm, go and curl on your machine.
