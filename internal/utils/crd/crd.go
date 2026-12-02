package crd

import (
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
)

// serverGroupsAndResourcesIface is the minimal discovery surface needed by checkCRDInstalled.
type serverGroupsAndResourcesIface interface {
	ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error)
}

// CheckCRDInstalled reports whether a CRD with the given groupVersion and kind is
// registered in the cluster. It is called once at startup; dynamic CRD installation
// after the controller starts is not yet handled.
func CheckCRDInstalled(restConfig *rest.Config, groupVersion, kind string, logger logr.Logger) bool {
	installed, err := DetectCRDInstalled(restConfig, groupVersion, kind, logger)
	if err != nil {
		logger.Error(err, "failed to discover API resources",
			"groupVersion", groupVersion, "kind", kind)
	}
	return installed
}

// DetectCRDInstalled reports whether a CRD with the given groupVersion and kind
// is registered in the cluster, returning an error when discovery could not
// determine API resources at all.
func DetectCRDInstalled(restConfig *rest.Config, groupVersion, kind string, logger logr.Logger) (bool, error) {
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(restConfig)
	if err != nil {
		return false, err
	}
	return detectCRDInstalled(discoveryClient, groupVersion, kind, logger)
}

func checkCRDInstalled(disc serverGroupsAndResourcesIface, groupVersion, kind string, logger logr.Logger) bool {
	installed, err := detectCRDInstalled(disc, groupVersion, kind, logger)
	if err != nil {
		logger.Error(err, "failed to discover API resources",
			"groupVersion", groupVersion, "kind", kind)
	}
	return installed
}

func detectCRDInstalled(disc serverGroupsAndResourcesIface, groupVersion, kind string, logger logr.Logger) (bool, error) {
	_, apiLists, err := disc.ServerGroupsAndResources()
	if err != nil {
		// Partial errors are common (e.g. unavailable API services); continue if we got results.
		if apiLists == nil {
			return false, err
		}
		logger.V(1).Info("partial error discovering API resources (this is usually fine)", "error", err)
	}

	for _, apiList := range apiLists {
		if apiList.GroupVersion == groupVersion {
			for _, resource := range apiList.APIResources {
				if resource.Kind == kind {
					return true, nil
				}
			}
		}
	}

	return false, nil
}

// KEDAGroupVersion and KEDAScaledObjectKind name the CRD DetectKEDA looks for.
const (
	KEDAGroupVersion     = "keda.sh/v1alpha1"
	KEDAScaledObjectKind = "ScaledObject"
)

// DetectTimeout bounds DetectKEDA's discovery read.
const DetectTimeout = 10 * time.Second

// groupVersionResourcer is the discovery read DetectKEDA makes.
type groupVersionResourcer interface {
	ServerResourcesForGroupVersion(groupVersion string) (*metav1.APIResourceList, error)
}

// DetectKEDA reports whether the KEDA ScaledObject CRD is served, reading
// discovery for keda.sh/v1alpha1 once, bounded by DetectTimeout.
//
// It reports absent only on an answer that proves it: a 404 for the
// group-version, or the group-version served without ScaledObject. Any
// other error -- Forbidden, a timeout, a refused connection -- reports
// present, with the error: a controller that cannot tell keeps the KEDA
// path it has always had, rather than turning every model passive.
// Read at startup; on a controller that found it absent, KEDAProber asks
// again while it runs and restarts the controller once KEDA is served.
func DetectKEDA(restConfig *rest.Config) (bool, error) {
	cfg := rest.CopyConfig(restConfig)
	if cfg.Timeout <= 0 || cfg.Timeout > DetectTimeout {
		cfg.Timeout = DetectTimeout
	}
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return true, err
	}
	return detectKEDA(dc)
}

func detectKEDA(d groupVersionResourcer) (bool, error) {
	list, err := d.ServerResourcesForGroupVersion(KEDAGroupVersion)
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return true, err
	case list == nil:
		return false, nil
	}
	for _, r := range list.APIResources {
		if r.Kind == KEDAScaledObjectKind {
			return true, nil
		}
	}
	return false, nil
}

// CheckLeaderWorkerSetCRD reports whether the LeaderWorkerSet CRD is installed.
// TODO: checked once at startup; handle LWS installed after controller starts.
func CheckLeaderWorkerSetCRD(restConfig *rest.Config, logger logr.Logger) bool {
	return CheckCRDInstalled(restConfig, "leaderworkerset.x-k8s.io/v1", "LeaderWorkerSet", logger)
}
