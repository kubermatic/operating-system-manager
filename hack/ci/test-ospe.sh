#!/usr/bin/env bash

# Copyright 2026 The Operating System Manager contributors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Checks the OperatingSystemProfileExtension controller in a cluster prepared by setup-osm-in-kind.sh:
# generation through the real OSP webhook, rendering into an OSC, updates, collisions, namespace
# scoping and deletion protection. No machine is booted.

set -euo pipefail

cd "$(dirname "$0")"/../..
source hack/lib.sh

NAMESPACE=kube-system
OTHER_NAMESPACE=ospe-e2e-other
EXTENSION=ospe-e2e
GENERATED=ospe-$EXTENSION
MACHINE_DEPLOYMENT=ospe-e2e
OSC=$MACHINE_DEPLOYMENT-$NAMESPACE-config
TESTDATA=hack/ci/testdata/ospe-e2e.yaml

# wait_until DESCRIPTION TIMEOUT_SECONDS COMMAND...: reruns COMMAND every 2 seconds until it succeeds.
wait_until() {
  local description=$1 timeout=$2
  shift 2
  local deadline=$(($(date +%s) + timeout))
  until "$@" > /dev/null 2>&1; do
    if [ "$(date +%s)" -ge "$deadline" ]; then
      echodate "FAIL: timed out after ${timeout}s waiting for: $description"
      kubectl -n $NAMESPACE get ospe $EXTENSION -o yaml 2> /dev/null || true
      kubectl -n $NAMESPACE logs deploy/operating-system-manager --tail=50 || true
      return 1
    fi
    sleep 2
  done
  echodate "OK: $description"
}

expect() {
  local description=$1
  shift
  if ! "$@" > /dev/null 2>&1; then
    echodate "FAIL: $description"
    return 1
  fi
  echodate "OK: $description"
}

ready_reason_is() {
  [ "$(kubectl -n $NAMESPACE get ospe $EXTENSION -o jsonpath='{.status.conditions[?(@.type=="Ready")].reason}')" = "$1" ]
}

generated_version() {
  kubectl -n $NAMESPACE get osp $GENERATED -o jsonpath='{.spec.version}'
}

version_changed_from() {
  [ "$(generated_version)" != "$1" ]
}

osc_has_file() {
  kubectl -n $NAMESPACE get osc $OSC -o json |
    jq -e --arg path "$1" '[.spec.bootstrapConfig.files[], .spec.provisioningConfig.files[]] | any(.path == $path)'
}

osc_file_contains() {
  kubectl -n $NAMESPACE get osc $OSC -o json |
    jq -r --arg path "$1" '[.spec.bootstrapConfig.files[], .spec.provisioningConfig.files[]][] | select(.path == $path) | .content.inline.data' |
    grep -qF -- "$2"
}

osc_has_generated_version() {
  kubectl -n $NAMESPACE get osc $OSC -o json | grep -qF -- "$(generated_version)"
}

rejects_base() {
  ! accepts_base "$1"
}

missing() {
  ! kubectl "$@" > /dev/null 2>&1
}

has_default_label() {
  [ "$(kubectl -n $NAMESPACE get osp "$1" -o jsonpath='{.metadata.labels.operatingsystemmanager\.k8c\.io/default-osp}')" = "true" ]
}

# accepts_base NAME: server-side dry run of an extension on NAME; fails when the API server rejects it.
accepts_base() {
  kubectl apply --dry-run=server -f - << EOF
apiVersion: operatingsystemmanager.k8c.io/v1alpha1
kind: OperatingSystemProfileExtension
metadata:
  name: ospe-e2e-base-check
  namespace: $NAMESPACE
spec:
  baseRef:
    name: $1
EOF
}

# rejects_handmade_generated_name: server-side dry run of an OSP named ospe-* without an extension owner.
rejects_handmade_generated_name() {
  ! kubectl apply --dry-run=server -f - << EOF
apiVersion: operatingsystemmanager.k8c.io/v1alpha1
kind: OperatingSystemProfile
metadata:
  name: ospe-handmade
  namespace: $NAMESPACE
spec:
  osName: ubuntu
  osVersion: "22.04"
  version: v1.0.0
  provisioningUtility: cloud-init
  supportedCloudProviders: [{name: aws}]
  bootstrapConfig: {}
  provisioningConfig: {}
EOF
}

no_status() {
  [ -z "$(kubectl -n $OTHER_NAMESPACE get ospe $EXTENSION -o jsonpath='{.status.conditions}')" ]
}

echodate "Waiting for OSM and its default OSPs"
kubectl -n $NAMESPACE rollout status deploy/operating-system-manager --timeout=5m
kubectl -n $NAMESPACE rollout status deploy/operating-system-manager-webhook --timeout=5m
wait_until "osp-ubuntu has the hook call sites" 120 \
  bash -c "kubectl -n $NAMESPACE get osp osp-ubuntu -o yaml | grep -qF 'ospe-run --point afterPackages'"

expect "osp-ubuntu carries the default OSP label" has_default_label osp-ubuntu
expect "API server rejects a non-default base" rejects_base ospe-anything
expect "API server accepts a default base" accepts_base osp-ubuntu
expect "OSP webhook rejects a hand-made OSP with the ospe- prefix" rejects_handmade_generated_name

echodate "Creating the extension and a MachineDeployment that uses it"
retry 5 kubectl apply -f $TESTDATA

wait_until "extension is Ready (Generated)" 120 ready_reason_is Generated
baseVersion=$(kubectl -n $NAMESPACE get osp osp-ubuntu -o jsonpath='{.spec.version}')
firstVersion=$(generated_version)
expect "generated version extends the base version ($firstVersion)" \
  bash -c "[[ '$firstVersion' == '$baseVersion'+ext.* ]]"
expect "generated OSP is controlled by the extension" \
  bash -c "kubectl -n $NAMESPACE get osp $GENERATED -o jsonpath='{.metadata.ownerReferences[?(@.controller==true)].kind}' | grep -qx OperatingSystemProfileExtension"

wait_until "OSC is rendered from the generated OSP" 120 osc_has_generated_version
expect "OSC has the runner" osc_has_file /opt/bin/ospe-run
expect "OSC has the preKubelet drop-in" osc_has_file /etc/systemd/system/kubelet.service.d/99-ospe-hooks.conf
expect "OSC has the afterPackages hook" osc_file_contains /opt/ospe/hooks/afterPackages "echo afterPackages"
expect "hook header carries timeoutSeconds" osc_file_contains /opt/ospe/hooks/afterContainerRuntime "# ospe-timeout=120"
expect "template braces in a hook survive OSC rendering" osc_file_contains /opt/ospe/hooks/afterContainerRuntime "--template '{{.status.id}}'"
expect "template braces in a file survive OSC rendering" osc_file_contains /etc/ospe-e2e/bootstrap.txt "literal: {{ .KubeVersion }}"

echodate "Updating the extension"
kubectl -n $NAMESPACE patch ospe $EXTENSION --type=json \
  -p '[{"op":"replace","path":"/spec/hooks/afterPackages/commands/0","value":"echo updated"}]'
wait_until "update produces a new generated version, accepted by the OSP webhook" 120 version_changed_from "$firstVersion"
wait_until "extension is Ready again" 60 ready_reason_is Generated
# The OSC controller watches MachineDeployments, not OSPs; touching the MachineDeployment starts the
# rotation that would otherwise wait for the periodic resync.
kubectl -n $NAMESPACE annotate machinedeployment $MACHINE_DEPLOYMENT e2e.k8c.io/touched="$(date +%s)" --overwrite
wait_until "OSC is re-rendered with the update" 120 osc_file_contains /opt/ospe/hooks/afterPackages "echo updated"

echodate "Adding a file that collides with the base"
lastGoodVersion=$(generated_version)
kubectl -n $NAMESPACE patch ospe $EXTENSION --type=json \
  -p '[{"op":"add","path":"/spec/files/-","value":{"path":"/opt/bin/setup","content":{"inline":{"data":"collision\n"}}}}]'
wait_until "collision is reported (CollisionWithBase)" 60 ready_reason_is CollisionWithBase
expect "last good generated OSP is kept" bash -c "[ '$(generated_version)' = '$lastGoodVersion' ]"
kubectl -n $NAMESPACE patch ospe $EXTENSION --type=json -p '[{"op":"remove","path":"/spec/files/1"}]'
wait_until "extension recovers after the collision is removed" 60 ready_reason_is Generated

echodate "Creating an extension outside OSM's namespace"
kubectl create namespace $OTHER_NAMESPACE
kubectl apply -f - << EOF
apiVersion: operatingsystemmanager.k8c.io/v1alpha1
kind: OperatingSystemProfileExtension
metadata:
  name: $EXTENSION
  namespace: $OTHER_NAMESPACE
spec:
  baseRef:
    name: osp-ubuntu
EOF
sleep 10
expect "extension in another namespace gets no status" no_status
expect "extension in another namespace generates no OSP" missing -n $OTHER_NAMESPACE get osp $GENERATED
kubectl delete namespace $OTHER_NAMESPACE --wait=false

echodate "Deleting the extension while the MachineDeployment uses it"
kubectl -n $NAMESPACE delete ospe $EXTENSION --wait=false
wait_until "deletion is blocked (InUse)" 60 ready_reason_is InUse
expect "generated OSP still exists" kubectl -n $NAMESPACE get osp $GENERATED

echodate "Deleting the MachineDeployment"
kubectl -n $NAMESPACE delete machinedeployment $MACHINE_DEPLOYMENT
# The in-use check polls every minute.
wait_until "extension is removed" 150 missing -n $NAMESPACE get ospe $EXTENSION
wait_until "generated OSP is garbage-collected" 60 missing -n $NAMESPACE get osp $GENERATED

echodate "OperatingSystemProfileExtension e2e passed"
