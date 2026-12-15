#!/usr/bin/env bash
# Installs the chart in a throwaway kind cluster and checks what watch, check and tag report.
# The cluster pulls images under real ECR names from a local registry; the ECR API is the fake
# in internal/fakeecr. Needs docker, kind, kubectl, helm, go and curl.
set -euo pipefail
cd "$(dirname "$0")/../.."

readonly NAME=ecr-keeper-e2e
readonly ECR=123456789012.dkr.ecr.eu-west-1.amazonaws.com
readonly NODE_IMAGE=kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5

# Docker Desktop cannot push to a port that docker picked, so this one is fixed.
readonly REGISTRY_PORT=${REGISTRY_PORT:-15001}
readonly REGISTRY=localhost:$REGISTRY_PORT

work=$(mktemp -d)
# Never the current context: everything below talks to the kind cluster only.
export KUBECONFIG=$work/kubeconfig
export AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test AWS_REGION=eu-west-1
unset AWS_PROFILE AWS_SESSION_TOKEN

cleanup() {
  status=$?
  if [ $status -ne 0 ]; then
    kubectl get pods -A || true
    kubectl logs -n keeper -l app.kubernetes.io/name=ecr-keeper --tail 50 || true
  fi
  kind delete cluster --name $NAME >/dev/null 2>&1 || true
  docker rm -f $NAME-registry $NAME-fakeecr >/dev/null 2>&1 || true
  rm -rf "$work"
  exit $status
}
trap cleanup EXIT

step() { printf '\n== %s\n' "$*"; }

# expect TEXT PATTERN: fails unless a line of TEXT matches PATTERN.
expect() {
  if ! grep -qE -- "$2" <<<"$1"; then
    printf 'expected a line like: %s\ngot:\n%s\n' "$2" "$1"
    exit 1
  fi
  echo "ok: $2"
}

# push NAME:TAG: builds an image of its own and prints its digest.
push() {
  printf 'FROM busybox:1.37\nLABEL image=%s\nCMD ["sleep", "infinity"]\n' "$1" |
    docker build -q --provenance=false -t "$REGISTRY/$1" - >/dev/null
  docker push -q "$REGISTRY/$1" >/dev/null
  curl -fsSI "$REGISTRY/v2/${1%:*}/manifests/${1#*:}" \
    -H 'Accept: application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.oci.image.index.v1+json' |
    awk 'tolower($1) == "docker-content-digest:" { print $2 }' | tr -d '\r'
}

step "cluster and registry"
kind create cluster --name $NAME --image $NODE_IMAGE --wait 120s
docker run -d --name $NAME-registry --network kind -p "127.0.0.1:$REGISTRY_PORT:5000" registry:3 >/dev/null
docker exec -i $NAME-control-plane sh -c "mkdir -p /etc/containerd/certs.d/$ECR && cat > /etc/containerd/certs.d/$ECR/hosts.toml" <<TOML
[host."http://$NAME-registry:5000"]
TOML
curl -fsS --retry 10 --retry-all-errors --retry-delay 1 "$REGISTRY/v2/" >/dev/null

step "images"
api=$(push api:v1)
web=$(push web:v1)
push web:v0 >/dev/null
push lost:v1 >/dev/null

# What ECR holds: rule 2 is about to delete api:v1; web:v0, lost and report are gone.
cat >"$work/images.json" <<JSON
{
  "api": [{"digest": "$api", "tags": ["v1"], "expires": 2}],
  "web": [{"digest": "$web", "tags": ["v1"]}],
  "lost": []
}
JSON
CGO_ENABLED=0 GOOS=linux GOARCH=$(docker version --format '{{.Server.Arch}}') go build -o "$work/fakeecr" ./test/e2e/fakeecr
docker run -d --name $NAME-fakeecr --network kind -p 127.0.0.1::8081 -v "$work:/data:ro" \
  busybox:1.37 /data/fakeecr /data/images.json >/dev/null
FAKE_ECR=http://$(docker port $NAME-fakeecr 8081 | head -1)
fake_ip=$(docker inspect -f '{{.NetworkSettings.Networks.kind.IPAddress}}' $NAME-fakeecr)

step "workloads"
kubectl create deployment api --image $ECR/api:v1
kubectl create deployment web --image $ECR/web:v0
kubectl create deployment lost --image $ECR/lost:v1
kubectl create cronjob report --image $ECR/report:v1 --schedule '0 0 1 1 *'
for name in api web lost; do kubectl rollout status deployment $name --timeout 120s; done
kubectl set image deployment/web "*=$ECR/web:v1"
kubectl rollout status deployment web --timeout 120s

step "check"
go build -o "$work/ecr-keeper" ./cmd/ecr-keeper
code=0
output=$(AWS_ENDPOINT_URL=$FAKE_ECR "$work/ecr-keeper" check --old-versions) || code=$?
echo "$output"
[ $code -eq 2 ] || { echo "check exited with $code, want 2"; exit 1; }
expect "$output" '^running +lost:v1 \([0-9a-f]{12}\) +not in ECR +pod default/lost-'
expect "$output" '^running +api:v1 \([0-9a-f]{12}\) +deleted within a day by rule 2 +pod default/api-'
expect "$output" '^scheduled +report:v1 +not in ECR +cronjob default/report$'
expect "$output" '^rollback +web:v0 +not in ECR +replicaset default/web-'
expect "$output" '^5 images in 4 repositories: 3 at risk, 1 old versions lost or about to be, 1 kept$'

step "watch, from the chart"
docker build -q -t ghcr.io/iasons/ecr-keeper:e2e . >/dev/null
kind load docker-image --name $NAME ghcr.io/iasons/ecr-keeper:e2e
cat >"$work/values.yaml" <<YAML
image: {tag: e2e}
env:
  - {name: AWS_ENDPOINT_URL, value: "http://$fake_ip:8081"}
  - {name: AWS_REGION, value: eu-west-1}
  - {name: AWS_ACCESS_KEY_ID, value: test}
  - {name: AWS_SECRET_ACCESS_KEY, value: test}
YAML
helm install keeper charts/ecr-keeper -n keeper --create-namespace -f "$work/values.yaml" --wait --timeout 120s >/dev/null
service=/api/v1/namespaces/keeper/services/keeper-ecr-keeper-watch:metrics/proxy/metrics
for _ in $(seq 30); do
  metrics=$(kubectl get --raw $service)
  grep -q '^ecr_keeper_last_check_timestamp_seconds [1-9]' <<<"$metrics" && break
  sleep 1
done
expect "$metrics" '^ecr_keeper_images\{need="running",status="expires"\} 1$'
expect "$metrics" '^ecr_keeper_images\{need="scheduled",status="gone"\} 1$'
expect "$metrics" '^ecr_keeper_image_at_risk\{account="123456789012",image="api:v1 \([0-9a-f]{12}\)",need="running",region="eu-west-1",repository="api",status="expires"\} 1$'
expect "$metrics" '^ecr_keeper_repositories_failed 0$'
expect "$(curl -fsS $FAKE_ECR)" "\"digest\":\"$api\",\"tags\":\[\"v1\"\]"

step "tagging, switched on by an upgrade"
helm upgrade keeper charts/ecr-keeper -n keeper -f "$work/values.yaml" --wait --timeout 120s \
  --set tagging.enabled=true --set tagging.cluster=e2e --set tagging.mode=apply >/dev/null
marker=in-use-e2e-$(cut -c8-19 <<<"$api")
for _ in $(seq 30); do
  held=$(curl -fsS $FAKE_ECR)
  grep -q "$marker" <<<"$held" && break
  sleep 1
done
expect "$held" "\"digest\":\"$api\",\"tags\":\[\"v1\",\"$marker\"\]"

step "all passed"
