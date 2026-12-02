package e2e

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/controllerstatus"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/registry"
	"github.com/llm-d-incubation/llm-d-scaling-manager/test/utils"
)

// Passive mode on a cluster with no KEDA (docs/proposals/passive-without-keda.md,
// issue #487). Run by make test-e2e-no-keda on a cluster the infra was
// deployed on with SCALER_BACKEND=none; every spec fails, never skips, when
// KEDA is there, since a run on the wrong cluster proves nothing.
//
// The model's own per-model entry says passive: false and wants one more
// replica, so the controller would scale it if it could: the spec shows the
// workload registered from its label, the would-be count published, active
// refused, and spec.replicas held for a window three HPA syncs long. The
// in-controller preflight fails keda.crd while the model is set active, and
// passes it ("absent: passive only") once the model is set passive. Then
// the label goes, and the controller forgets the workload.
var _ = Describe("Passive mode without KEDA", Serial, Label("no-keda"), Ordered, func() {
	m := newPassiveModel("nokeda")
	var (
		pc    *utils.PrometheusClient
		since time.Time
	)

	// sel selects the model's series: the variant is named after its
	// Deployment, there being no ScaledObject.
	sel := func() string {
		return fmt.Sprintf(`exported_namespace=%q,variant_name=%q`, cfg.LLMDNamespace, m.deployment())
	}

	BeforeAll(func() {
		Expect(cfg.UseSimulator).To(BeTrue(), "needs the simulator's --fake-metrics: set USE_SIMULATOR=true")
		By("Checking the cluster serves no KEDA: this suite proves nothing on one that does")
		_, err := k8sClient.Discovery().ServerResourcesForGroupVersion("keda.sh/v1alpha1")
		Expect(errors.IsNotFound(err)).To(BeTrue(),
			"keda.sh/v1alpha1 must not be served (got %v): deploy the infra with SCALER_BACKEND=none on a cluster without KEDA", err)

		By("Running the in-controller preflight, as the one manifest does (--self-check-interval)")
		enableSelfCheck()
		since = time.Now()

		pc = passiveProm()
		snapshotPolicy()
		DeferCleanup(m.remove)

		By("Writing the model's entry: thresholds that want one more replica, and passive: false")
		m.policy(wouldScaleUp, ptr.To(false))

		By("Standing the model up at 1 replica, then labelling its Deployment for registration")
		m.create(1, false)
		labelDeployment(m.deployment(), map[string]string{registry.ObserveLabel: "true"}, map[string]string{
			registry.ModelIDAnnotation:     m.modelID(),
			registry.MinReplicasAnnotation: "1",
			registry.MaxReplicasAnnotation: "4",
		})
	})

	It("says in the controller status that KEDA is absent", func() {
		Eventually(func(g Gomega) {
			cm, err := k8sClient.CoreV1().ConfigMaps(cfg.LLMSMNamespace).Get(ctx, controllerstatus.ConfigMapName, metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(cm.Data[controllerstatus.KeyKEDAAbsent]).To(ContainSubstring("every model is passive"))
			GinkgoWriter.Printf("NO-KEDA-EVIDENCE %s: %s\n", controllerstatus.KeyKEDAAbsent, cm.Data[controllerstatus.KeyKEDAAbsent])
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("registers the labelled workload and refuses active", func() {
		expectLog(since, 3*time.Minute, "Passive mode entered", m.modelID(), `"mode": "hold"`, `"source": "noKEDA"`)
		expectLog(since, time.Minute, "Active refused", m.modelID())
	})

	It("publishes the would-be count in hold, and scales nothing", func() {
		Eventually(func(g Gomega) {
			desired := promValue(pc, "max(llmsm_desired_replicas{"+sel()+"})")
			on := promValue(pc, "max(llmsm_passive_mode{"+sel()+`,mode="hold"})`)
			g.Expect(on).To(Equal(1.0), "llmsm_passive_mode{mode=hold} is %v", on)
			g.Expect(wouldScaleUp.wants(desired, 1)).To(BeTrue(),
				"llmsm_desired_replicas=%v: the controller does not yet want to scale up from 1", desired)
			GinkgoWriter.Printf("NO-KEDA-EVIDENCE desired=%v passive_mode{hold}=%v at %s\n", desired, on, time.Now().UTC().Format(time.RFC3339))
		}, 4*time.Minute, 5*time.Second).Should(Succeed())

		rec := recordReplicas(m.deployment())
		time.Sleep(passiveHoldWindow)
		samples := rec.Stop("no-keda-hold")
		expectSpecHeld("no-keda-hold", samples, 1)
		desired := promValue(pc, "max(llmsm_desired_replicas{"+sel()+"})")
		Expect(wouldScaleUp.wants(desired, 1)).To(BeTrue(),
			"after the window llmsm_desired_replicas=%v: a window in which the controller wanted nothing proves nothing", desired)
	})

	It("fails keda.crd while the model is set active, naming it", func() {
		Eventually(func(g Gomega) {
			crd, ready := preflightStatus(g)
			g.Expect(crd).To(HavePrefix("fail:"), "preflight.keda.crd")
			g.Expect(crd).To(ContainSubstring(m.modelID()), "preflight.keda.crd")
			g.Expect(ready).To(ContainSubstring("keda.crd"), "ready")
			GinkgoWriter.Printf("NO-KEDA-EVIDENCE set active: ready=%q keda.crd=%q\n", ready, crd)
		}, 3*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("reads ready on KEDA once every model is passive", func() {
		m.policy(wouldScaleUp, ptr.To(true))
		Eventually(func(g Gomega) {
			crd, ready := preflightStatus(g)
			g.Expect(crd).To(HavePrefix("ok: absent: passive only"), "preflight.keda.crd")
			// The e2e install is not the one manifest, so a check unrelated
			// to KEDA may fail here: ready must name no keda.* check.
			g.Expect(ready).NotTo(ContainSubstring("keda."), "ready")
			GinkgoWriter.Printf("NO-KEDA-EVIDENCE passive only: ready=%q keda.crd=%q\n", ready, crd)
		}, 3*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("forgets the workload once its label is removed", func() {
		labelDeployment(m.deployment(), map[string]string{registry.ObserveLabel: ""}, nil)
		Eventually(func(g Gomega) {
			on := promValue(pc, "max(llmsm_passive_mode{"+sel()+"})")
			g.Expect(on).To(Equal(-1.0), "llmsm_passive_mode for %s is still %v", m.deployment(), on)
		}, 3*time.Minute, 5*time.Second).Should(Succeed())
	})
})

// labelDeployment merges labels and annotations into the model namespace's
// Deployment name; an empty label value removes the label.
func labelDeployment(name string, labels, annotations map[string]string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		dep, err := k8sClient.AppsV1().Deployments(cfg.LLMDNamespace).Get(ctx, name, metav1.GetOptions{})
		g.Expect(err).NotTo(HaveOccurred())
		if dep.Labels == nil {
			dep.Labels = map[string]string{}
		}
		for k, v := range labels {
			if v == "" {
				delete(dep.Labels, k)
			} else {
				dep.Labels[k] = v
			}
		}
		if len(annotations) > 0 && dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		for k, v := range annotations {
			dep.Annotations[k] = v
		}
		_, err = k8sClient.AppsV1().Deployments(cfg.LLMDNamespace).Update(context.Background(), dep, metav1.UpdateOptions{})
		g.Expect(err).NotTo(HaveOccurred())
	}, 30*time.Second, time.Second).Should(Succeed())
	GinkgoWriter.Printf("NO-KEDA-EVIDENCE %s labels %v annotations %v at %s\n",
		types.NamespacedName{Namespace: cfg.LLMDNamespace, Name: name}, labels, annotations, time.Now().UTC().Format(time.RFC3339))
}

// selfCheckArg runs the in-controller preflight every 30 s; the one manifest
// sets --self-check-interval=1m, which the e2e install does not.
const selfCheckArg = "--self-check-interval=30s"

// selfCheckRBAC is the ClusterRole and ClusterRoleBinding that let the
// controller read the KEDA CRD by name, as the one manifest's
// self-check-clusterrole.yaml does; the e2e install has no such grant.
const selfCheckRBAC = "scaling-manager-e2e-no-keda-self-check"

// enableSelfCheck grants the controller the keda.crd read, adds
// selfCheckArg to it and waits for the rollout; the cleanup undoes both.
// The arguments are left alone when an interval is set already.
func enableSelfCheck() {
	GinkgoHelper()
	deps := k8sClient.AppsV1().Deployments(cfg.LLMSMNamespace)
	dep, err := deps.Get(ctx, utils.ControllerDeploymentName, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())
	sa := dep.Spec.Template.Spec.ServiceAccountName
	Expect(sa).NotTo(BeEmpty(), "the controller Deployment names no ServiceAccount")
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: selfCheckRBAC}, Rules: []rbacv1.PolicyRule{{
		APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"},
		ResourceNames: []string{"scaledobjects.keda.sh"}, Verbs: []string{"get"}}}}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: selfCheckRBAC},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: selfCheckRBAC},
		Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: sa, Namespace: cfg.LLMSMNamespace}}}
	_, err = k8sClient.RbacV1().ClusterRoles().Create(ctx, role, metav1.CreateOptions{})
	if !errors.IsAlreadyExists(err) {
		Expect(err).NotTo(HaveOccurred())
	}
	_, err = k8sClient.RbacV1().ClusterRoleBindings().Create(ctx, binding, metav1.CreateOptions{})
	if !errors.IsAlreadyExists(err) {
		Expect(err).NotTo(HaveOccurred())
	}
	DeferCleanup(func() {
		_ = k8sClient.RbacV1().ClusterRoleBindings().Delete(context.Background(), selfCheckRBAC, metav1.DeleteOptions{})
		_ = k8sClient.RbacV1().ClusterRoles().Delete(context.Background(), selfCheckRBAC, metav1.DeleteOptions{})
	})

	i := slices.IndexFunc(dep.Spec.Template.Spec.Containers, func(c corev1.Container) bool {
		return c.Name == utils.ControllerContainerName
	})
	Expect(i).To(BeNumerically(">=", 0), "no %s container in the controller", utils.ControllerContainerName)
	original := slices.Clone(dep.Spec.Template.Spec.Containers[i].Args)
	if slices.ContainsFunc(original, func(a string) bool { return strings.HasPrefix(a, "--self-check-interval") }) {
		return
	}
	setArgs := func(args []string) {
		Eventually(func(g Gomega) {
			d, err := deps.Get(ctx, utils.ControllerDeploymentName, metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())
			d.Spec.Template.Spec.Containers[i].Args = args
			_, err = deps.Update(ctx, d, metav1.UpdateOptions{})
			g.Expect(err).NotTo(HaveOccurred())
		}, 30*time.Second, time.Second).Should(Succeed())
		Eventually(func(g Gomega) {
			d, err := deps.Get(ctx, utils.ControllerDeploymentName, metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())
			want := ptr.Deref(d.Spec.Replicas, 1)
			g.Expect(d.Status.ObservedGeneration).To(BeNumerically(">=", d.Generation))
			g.Expect(d.Status.UpdatedReplicas).To(Equal(want))
			g.Expect(d.Status.ReadyReplicas).To(Equal(want))
			g.Expect(d.Status.Replicas).To(Equal(want), "old controller pods still running")
		}, 4*time.Minute, 5*time.Second).Should(Succeed())
	}
	setArgs(append(slices.Clone(original), selfCheckArg))
	GinkgoWriter.Printf("NO-KEDA-EVIDENCE controller args %v at %s\n", append(slices.Clone(original), selfCheckArg), time.Now().UTC().Format(time.RFC3339))
	DeferCleanup(func() { setArgs(original) })
}

// preflightStatus reads the in-controller preflight's keda.crd value and
// ready from the controller status; both must be there.
func preflightStatus(g Gomega) (kedaCRD, ready string) {
	cm, err := k8sClient.CoreV1().ConfigMaps(cfg.LLMSMNamespace).Get(ctx, controllerstatus.ConfigMapName, metav1.GetOptions{})
	g.Expect(err).NotTo(HaveOccurred())
	kedaCRD, ok := cm.Data[controllerstatus.KeyPreflightPrefix+"keda.crd"]
	g.Expect(ok).To(BeTrue(), "no preflight.keda.crd yet: has the self-check run?")
	ready, ok = cm.Data[controllerstatus.KeyReady]
	g.Expect(ok).To(BeTrue(), "no ready yet")
	return kedaCRD, ready
}
