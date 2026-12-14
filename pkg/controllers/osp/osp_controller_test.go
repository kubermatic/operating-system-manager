/*
Copyright 2026 The Operating System Manager contributors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package osp

import (
	"testing"

	"k8c.io/operating-system-manager/pkg/crd/osm/v1alpha1"
)

func TestOSPReconcilerLabelsDefaultOSP(t *testing.T) {
	source := &v1alpha1.OperatingSystemProfile{Spec: v1alpha1.OperatingSystemProfileSpec{Version: "v1.0.0"}}

	// An existing OSP at the same version keeps its spec but still gets the label.
	existing := &v1alpha1.OperatingSystemProfile{Spec: v1alpha1.OperatingSystemProfileSpec{Version: "v1.0.0", OSVersion: "kept"}}
	_, reconcile := ospReconciler("osp-ubuntu", source)()
	osp, err := reconcile(existing)
	if err != nil {
		t.Fatal(err)
	}
	if osp.Labels[v1alpha1.DefaultOSPLabel] != "true" {
		t.Errorf("default OSP must carry %s=true, got labels %v", v1alpha1.DefaultOSPLabel, osp.Labels)
	}
	if osp.Spec.OSVersion != "kept" {
		t.Error("spec must not change while the version is the same")
	}
}
