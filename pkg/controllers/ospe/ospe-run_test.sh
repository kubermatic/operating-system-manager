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

# Self-check for the ospe-run hook runner. Usage: ospe-run_test.sh PATH_TO_OSPE_RUN
# It rewrites the runner's absolute paths into a temporary root.
set -u
test_root=$(mktemp -d); trap 'rm -rf "$test_root"' EXIT
sed -e "s#/opt/ospe#$test_root/opt/ospe#; s#/var/lib/ospe#$test_root/state#g; s#/opt/bin/#$test_root/bin/#g" "$1" > "$test_root/run"; chmod +x "$test_root/run"
mkdir -p "$test_root/opt/ospe/hooks" "$test_root/bin"; echo 'echo setup' > "$test_root/bin/setup"
hooks_dir=$test_root/opt/ospe/hooks; passed=0; failed=0
check() { if [ "$2" = "$3" ]; then passed=$((passed+1)); else failed=$((failed+1)); echo "FAIL $1: want '$3' got '$2'"; fi; }
run_point() { "$test_root/run" --point "$1" >/dev/null 2>&1; echo $?; }
once_header="# ospe-run-once=true
# ospe-watch=$test_root/bin/setup"
every_start_header="# ospe-timeout=10
# ospe-run-once=false
# ospe-backoff-cap=0"
# write_hook POINT COMMAND [HEADER]: writes a hook file the way OSM renders it
write_hook() { printf '#!/bin/bash\n%s\nset -xeuo pipefail\n%s\n' "${3:-$once_header}" "$2" > "$hooks_dir/$1"; }

check "missing hook exits 0" "$(run_point afterPackages)" 0
check "no point arg fails" "$("$test_root/run" >/dev/null 2>&1; echo $?)" 1
write_hook afterPackages true
check "success exits 0" "$(run_point afterPackages)" 0
check "done marker written" "$([ -f $test_root/state/afterPackages.done ] && echo y)" y
write_hook afterPackages 'exit 1'
check "done hook skipped" "$(run_point afterPackages)" 0
write_hook afterContainerRuntime 'exit 7'
check "failure exits 1" "$(run_point afterContainerRuntime)" 1
check "failure counted" "$(cat $test_root/state/afterContainerRuntime.failures)" 1
check "log line + backoff" "$("$test_root/run" --point afterContainerRuntime 2>/dev/null | tail -1)" "ospe: hook afterContainerRuntime failed (failure 2, exit 7)"
write_hook beforeKubeletStart 'sleep 5' "# ospe-timeout=1
$once_header"
check "header timeout -> 124" "$("$test_root/run" --point beforeKubeletStart 2>/dev/null | tail -1)" "ospe: hook beforeKubeletStart failed (failure 1, exit 124)"
write_hook postProvisioning "true
# ospe-timeout=x
# ospe-run-once=false"
check "header only read before set line" "$(run_point postProvisioning)" 0
check "commands do not override run-once" "$([ -f $test_root/state/postProvisioning.done ] && echo y)" y
write_hook preProvisioning "sed -i.bak 's/setup/edited/' $test_root/bin/setup"
check "edit of setup exits 1" "$(run_point preProvisioning)" 1
check "edit marks done" "$([ -f $test_root/state/preProvisioning.done ] && echo y)" y
check "edit not a failure" "$([ -f $test_root/state/preProvisioning.failures ] && echo y || echo n)" n
check "rerun after edit skips" "$(run_point preProvisioning)" 0
write_hook preKubelet true "$every_start_header"
run_point preKubelet >/dev/null; run_point preKubelet >/dev/null
check "preKubelet no marker" "$([ -f $test_root/state/preKubelet.done ] && echo y || echo n)" n
write_hook preKubelet 'exit 3' "$every_start_header"
check "preKubelet failure exits 1" "$(run_point preKubelet)" 1
started=$(date +%s)
run_point preKubelet > /dev/null
check "preKubelet retry does not sleep" "$(($(date +%s) - started < 3))" 1
echo "passed=$passed failed=$failed"; [ $failed -eq 0 ]
