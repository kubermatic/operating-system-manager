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

package ospe

import (
	"context"
	"errors"
	"strings"
	"testing"

	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"
	"k8c.io/operating-system-manager/pkg/controllers/osc/resources"
	osmv1alpha1 "k8c.io/operating-system-manager/pkg/crd/osm/v1alpha1"
	testUtil "k8c.io/operating-system-manager/pkg/test/util"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrlruntime "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimefakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	testNamespace        = "kube-system"
	testOSPExtensionName = "corp"
)

func newTestReconciler(t *testing.T, objects ...ctrlruntimeclient.Object) (*Reconciler, ctrlruntimeclient.Client) {
	t.Helper()
	return newTestReconcilerWithInterceptor(t, interceptor.Funcs{}, objects...)
}

func newTestReconcilerWithInterceptor(t *testing.T, funcs interceptor.Funcs, objects ...ctrlruntimeclient.Object) (*Reconciler, ctrlruntimeclient.Client) {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := osmv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := clusterv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	client := ctrlruntimefakeclient.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objects...).
		WithStatusSubresource(&osmv1alpha1.OperatingSystemProfileExtension{}).
		WithIndex(&osmv1alpha1.OperatingSystemProfileExtension{}, baseRefIndex, indexBaseRef).
		WithInterceptorFuncs(funcs).
		Build()

	return &Reconciler{
		Client:       client,
		apiReader:    client,
		workerClient: client,
		recorder:     record.NewFakeRecorder(10),
		log:          testUtil.DefaultLogger,
		namespace:    testNamespace,
	}, client
}

func testBase(t *testing.T) *osmv1alpha1.OperatingSystemProfile {
	t.Helper()

	base := loadDefaultOSP(t, "osp-ubuntu")
	base.Name = "osp-ubuntu"
	base.Namespace = testNamespace
	base.Labels = map[string]string{osmv1alpha1.DefaultOSPLabel: "true"}
	return base
}

func testOSPExtension() *osmv1alpha1.OperatingSystemProfileExtension {
	ospExtension := newOSPExtension(baselineSpec())
	ospExtension.Name = testOSPExtensionName
	ospExtension.Namespace = testNamespace
	return ospExtension
}

func reconcileOSPExtension(t *testing.T, r *Reconciler) reconcile.Result {
	t.Helper()

	result, err := r.Reconcile(context.Background(), ctrlruntime.Request{NamespacedName: types.NamespacedName{Namespace: testNamespace, Name: testOSPExtensionName}})
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	return result
}

func getOSPExtension(t *testing.T, client ctrlruntimeclient.Client) *osmv1alpha1.OperatingSystemProfileExtension {
	t.Helper()

	ospExtension := &osmv1alpha1.OperatingSystemProfileExtension{}
	if err := client.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: testOSPExtensionName}, ospExtension); err != nil {
		t.Fatalf("failed to get extension: %v", err)
	}
	return ospExtension
}

func getGenerated(t *testing.T, client ctrlruntimeclient.Client) *osmv1alpha1.OperatingSystemProfile {
	t.Helper()

	osp := &osmv1alpha1.OperatingSystemProfile{}
	if err := client.Get(context.Background(), types.NamespacedName{Name: GeneratedName(testOSPExtensionName), Namespace: testNamespace}, osp); err != nil {
		t.Fatalf("failed to get generated OSP: %v", err)
	}
	return osp
}

func assertReady(t *testing.T, ospExtension *osmv1alpha1.OperatingSystemProfileExtension, status metav1.ConditionStatus, reason string) {
	t.Helper()

	cond := meta.FindStatusCondition(ospExtension.Status.Conditions, osmv1alpha1.ExtensionConditionReady)
	if cond == nil {
		t.Fatal("Ready condition missing")
	}
	if cond.Status != status || cond.Reason != reason {
		t.Fatalf("got Ready=%s/%s (%s), want %s/%s", cond.Status, cond.Reason, cond.Message, status, reason)
	}
}

func TestReconcileGeneratesOSP(t *testing.T) {
	r, client := newTestReconciler(t, testBase(t), testOSPExtension())

	reconcileOSPExtension(t, r)

	ospExtension := getOSPExtension(t, client)
	assertReady(t, ospExtension, metav1.ConditionTrue, osmv1alpha1.ExtensionReasonGenerated)
	if !strings.Contains(strings.Join(ospExtension.Finalizers, ","), InUseProtectionFinalizer) {
		t.Error("finalizer not added")
	}

	generated := getGenerated(t, client)
	if !metav1.IsControlledBy(generated, ospExtension) {
		t.Error("generated OSP is not controlled by the extension")
	}
	if ref := metav1.GetControllerOf(generated); ref.Kind != osmv1alpha1.OperatingSystemProfileExtensionKindName {
		t.Errorf("unexpected owner kind %s", ref.Kind)
	}
	if generated.Labels[ManagedByLabel] != ManagedByValue || generated.Labels[BaseOSPLabel] != "osp-ubuntu" {
		t.Errorf("unexpected labels %v", generated.Labels)
	}
	if ospExtension.Status.GeneratedProfile != "ospe-corp" || ospExtension.Status.GeneratedVersion != generated.Spec.Version || ospExtension.Status.BaseVersion != testBase(t).Spec.Version {
		t.Errorf("unexpected status %+v", ospExtension.Status)
	}

	// A second reconcile must not change anything.
	before := generated.ResourceVersion
	reconcileOSPExtension(t, r)
	if after := getGenerated(t, client).ResourceVersion; after != before {
		t.Errorf("second reconcile updated the generated OSP (%s -> %s)", before, after)
	}
}

func TestReconcileBaseMissingThenPresent(t *testing.T) {
	r, client := newTestReconciler(t, testOSPExtension())

	reconcileOSPExtension(t, r)
	assertReady(t, getOSPExtension(t, client), metav1.ConditionFalse, osmv1alpha1.ExtensionReasonBaseNotFound)

	if err := client.Create(context.Background(), testBase(t)); err != nil {
		t.Fatal(err)
	}
	reconcileOSPExtension(t, r)
	assertReady(t, getOSPExtension(t, client), metav1.ConditionTrue, osmv1alpha1.ExtensionReasonGenerated)
}

func TestReconcileBaseUpgrade(t *testing.T) {
	base := testBase(t)
	r, client := newTestReconciler(t, base, testOSPExtension())
	reconcileOSPExtension(t, r)
	firstVersion := getGenerated(t, client).Spec.Version

	base = base.DeepCopy()
	if err := client.Get(context.Background(), types.NamespacedName{Name: base.Name, Namespace: testNamespace}, base); err != nil {
		t.Fatal(err)
	}
	base.Spec.Version = "v9.9.9"
	if err := client.Update(context.Background(), base); err != nil {
		t.Fatal(err)
	}
	reconcileOSPExtension(t, r)

	got := getGenerated(t, client).Spec.Version
	if got == firstVersion || !strings.HasPrefix(got, "v9.9.9+ext.") {
		t.Errorf("generated OSP not re-rendered for the new base: %s", got)
	}
	if ospExtension := getOSPExtension(t, client); ospExtension.Status.BaseVersion != "v9.9.9" {
		t.Errorf("status baseVersion %s", ospExtension.Status.BaseVersion)
	}
}

func TestReconcileKeepsLastGoodOSPOnCollision(t *testing.T) {
	base := testBase(t)
	r, client := newTestReconciler(t, base, testOSPExtension())
	reconcileOSPExtension(t, r)
	goodVersion := getGenerated(t, client).Spec.Version

	// The new base ships the extension's NTP file itself.
	if err := client.Get(context.Background(), types.NamespacedName{Name: base.Name, Namespace: testNamespace}, base); err != nil {
		t.Fatal(err)
	}
	base.Spec.Version = "v9.9.9"
	base.Spec.ProvisioningConfig.Files = append(base.Spec.ProvisioningConfig.Files, inlineFile("/etc/systemd/timesyncd.conf.d/50-corp-ntp.conf", "", "").File)
	if err := client.Update(context.Background(), base); err != nil {
		t.Fatal(err)
	}
	reconcileOSPExtension(t, r)

	assertReady(t, getOSPExtension(t, client), metav1.ConditionFalse, osmv1alpha1.ExtensionReasonCollisionWithBase)
	if got := getGenerated(t, client).Spec.Version; got != goodVersion {
		t.Errorf("last good generated OSP was changed: %s -> %s", goodVersion, got)
	}
}

func TestReconcileNameConflict(t *testing.T) {
	foreign := testBase(t)
	foreign.Name = "ospe-corp"
	r, client := newTestReconciler(t, testBase(t), testOSPExtension(), foreign)

	reconcileOSPExtension(t, r)

	assertReady(t, getOSPExtension(t, client), metav1.ConditionFalse, osmv1alpha1.ExtensionReasonNameConflict)
	if generated := getGenerated(t, client); len(generated.OwnerReferences) != 0 {
		t.Error("foreign OSP was adopted")
	}
}

func TestReconcileInvalidProfile(t *testing.T) {
	ospExtension := testOSPExtension()
	ospExtension.Spec.Units = []osmv1alpha1.ExtensionUnit{{Unit: osmv1alpha1.Unit{Name: "corp-agent.service"}}}
	r, client := newTestReconciler(t, testBase(t), ospExtension)

	reconcileOSPExtension(t, r)

	assertReady(t, getOSPExtension(t, client), metav1.ConditionFalse, osmv1alpha1.ExtensionReasonInvalidProfile)
	err := client.Get(context.Background(), types.NamespacedName{Name: "ospe-corp", Namespace: testNamespace}, &osmv1alpha1.OperatingSystemProfile{})
	if !kerrors.IsNotFound(err) {
		t.Errorf("no OSP must be generated for an invalid profile, got %v", err)
	}
}

func TestReconcileDeletionWaitsForMachineDeployments(t *testing.T) {
	md := &clusterv1alpha1.MachineDeployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "workers",
			Namespace:   testNamespace,
			Annotations: map[string]string{resources.MachineDeploymentOSPAnnotation: "ospe-corp"},
		},
	}
	r, client := newTestReconciler(t, testBase(t), testOSPExtension(), md)
	reconcileOSPExtension(t, r)

	if err := client.Delete(context.Background(), getOSPExtension(t, client)); err != nil {
		t.Fatal(err)
	}

	result := reconcileOSPExtension(t, r)
	if result.RequeueAfter != inUseRequeueInterval {
		t.Errorf("expected a requeue while in use, got %+v", result)
	}
	ospExtension := getOSPExtension(t, client)
	assertReady(t, ospExtension, metav1.ConditionFalse, osmv1alpha1.ExtensionReasonInUse)
	if message := meta.FindStatusCondition(ospExtension.Status.Conditions, osmv1alpha1.ExtensionConditionReady).Message; !strings.Contains(message, "kube-system/workers") {
		t.Errorf("in-use message must name the MachineDeployment: %s", message)
	}

	if err := client.Delete(context.Background(), md); err != nil {
		t.Fatal(err)
	}
	reconcileOSPExtension(t, r)

	err := client.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: testOSPExtensionName}, &osmv1alpha1.OperatingSystemProfileExtension{})
	if !kerrors.IsNotFound(err) {
		t.Errorf("extension must be gone once no MachineDeployment uses it, got %v", err)
	}
}

func TestOSPExtensionsForBase(t *testing.T) {
	otherBase := testOSPExtension()
	otherBase.Name = "gpu"
	otherBase.Spec.BaseRef.Name = "osp-flatcar"
	otherNamespace := testOSPExtension()
	otherNamespace.Namespace = "other-namespace"
	r, _ := newTestReconciler(t, testOSPExtension(), otherBase, otherNamespace)

	requests := r.ospExtensionsForBase(context.Background(), testBase(t))
	if len(requests) != 1 || requests[0].Name != testOSPExtensionName || requests[0].Namespace != testNamespace {
		t.Errorf("unexpected requests %+v", requests)
	}
}

func TestReconcileDeletionInTerminatingNamespace(t *testing.T) {
	md := &clusterv1alpha1.MachineDeployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "workers",
			Namespace:   testNamespace,
			Annotations: map[string]string{resources.MachineDeploymentOSPAnnotation: "ospe-corp"},
		},
	}
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testNamespace, Finalizers: []string{"kubernetes"}}}
	r, client := newTestReconciler(t, testBase(t), testOSPExtension(), md, namespace)
	reconcileOSPExtension(t, r)

	if err := client.Delete(context.Background(), namespace); err != nil {
		t.Fatal(err)
	}
	if err := client.Delete(context.Background(), getOSPExtension(t, client)); err != nil {
		t.Fatal(err)
	}

	if result := reconcileOSPExtension(t, r); result.RequeueAfter != 0 {
		t.Errorf("a terminating namespace must not wait for MachineDeployments, got %+v", result)
	}
	err := client.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: testOSPExtensionName}, &osmv1alpha1.OperatingSystemProfileExtension{})
	if !kerrors.IsNotFound(err) {
		t.Errorf("extension must be gone in a terminating namespace, got %v", err)
	}
}

func TestReconcileUnsupportedBase(t *testing.T) {
	assertNoGeneratedOSP := func(t *testing.T, client ctrlruntimeclient.Client) {
		t.Helper()
		err := client.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: GeneratedName(testOSPExtensionName)}, &osmv1alpha1.OperatingSystemProfile{})
		if !kerrors.IsNotFound(err) {
			t.Errorf("no OSP must be generated from an unsupported base, got %v", err)
		}
	}

	t.Run("generated OSP as base", func(t *testing.T) {
		generatedBase := testBase(t)
		generatedBase.Name = "ospe-other"
		ospExtension := testOSPExtension()
		ospExtension.Spec.BaseRef.Name = generatedBase.Name
		r, client := newTestReconciler(t, generatedBase, ospExtension)

		reconcileOSPExtension(t, r)

		assertReady(t, getOSPExtension(t, client), metav1.ConditionFalse, osmv1alpha1.ExtensionReasonUnsupportedBase)
		assertNoGeneratedOSP(t, client)
	})

	t.Run("default name without the default label", func(t *testing.T) {
		base := testBase(t)
		base.Labels = nil
		r, client := newTestReconciler(t, base, testOSPExtension())

		reconcileOSPExtension(t, r)
		assertReady(t, getOSPExtension(t, client), metav1.ConditionFalse, osmv1alpha1.ExtensionReasonUnsupportedBase)
		assertNoGeneratedOSP(t, client)

		// Once OSM labels it as its default, the base watch reconciles the extension to Ready.
		if err := client.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: base.Name}, base); err != nil {
			t.Fatal(err)
		}
		base.Labels = map[string]string{osmv1alpha1.DefaultOSPLabel: "true"}
		if err := client.Update(context.Background(), base); err != nil {
			t.Fatal(err)
		}
		reconcileOSPExtension(t, r)
		assertReady(t, getOSPExtension(t, client), metav1.ConditionTrue, osmv1alpha1.ExtensionReasonGenerated)
	})
}

func TestIsSupportedBase(t *testing.T) {
	for name, want := range map[string]bool{
		"osp-ubuntu":             true,
		"osp-flatcar":            true,
		"ospe-corp":              false,
		"osp-flatcar-cloud-init": false,
		"my-custom-osp":          false,
	} {
		osp := &osmv1alpha1.OperatingSystemProfile{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace}}
		if got := isSupportedBase.Generic(event.GenericEvent{Object: osp}); got != want {
			t.Errorf("%s: got %t, want %t", name, got, want)
		}
	}
}

func TestReconcileDeletionWhenNamespaceIsForbidden(t *testing.T) {
	forbidNamespaces := interceptor.Funcs{Get: func(ctx context.Context, client ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
		if _, ok := obj.(*corev1.Namespace); ok {
			return kerrors.NewForbidden(corev1.Resource("namespaces"), key.Name, errors.New("no RBAC"))
		}
		return client.Get(ctx, key, obj, opts...)
	}}
	r, client := newTestReconcilerWithInterceptor(t, forbidNamespaces, testBase(t), testOSPExtension())
	reconcileOSPExtension(t, r)

	if err := client.Delete(context.Background(), getOSPExtension(t, client)); err != nil {
		t.Fatal(err)
	}
	reconcileOSPExtension(t, r)

	err := client.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: testOSPExtensionName}, &osmv1alpha1.OperatingSystemProfileExtension{})
	if !kerrors.IsNotFound(err) {
		t.Errorf("an unused extension must be deleted even without permission to read the namespace, got %v", err)
	}
}

func TestExtensionsServed(t *testing.T) {
	gk := osmv1alpha1.SchemeGroupVersion.WithKind(osmv1alpha1.OperatingSystemProfileExtensionKindName).GroupKind()
	for name, listErr := range map[string]error{
		"served":            nil,
		"CRD not installed": &meta.NoKindMatchError{GroupKind: gk},
		"RBAC missing":      kerrors.NewForbidden(osmv1alpha1.SchemeGroupVersion.WithResource("operatingsystemprofileextensions").GroupResource(), "", errors.New("no RBAC")),
	} {
		t.Run(name, func(t *testing.T) {
			failList := interceptor.Funcs{List: func(ctx context.Context, client ctrlruntimeclient.WithWatch, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
				if listErr != nil {
					return listErr
				}
				return client.List(ctx, list, opts...)
			}}
			_, client := newTestReconcilerWithInterceptor(t, failList)
			if err := extensionsServed(context.Background(), client, testNamespace); (err == nil) != (listErr == nil) {
				t.Errorf("got %v, want error = %t", err, listErr != nil)
			}
		})
	}
}
