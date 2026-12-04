package collector

import (
	"context"
	"testing"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
)

// shmPod is servingPod with an engine container that mounts volume at
// mountPath.
func shmPod(name string, volume corev1.Volume, mountPath string) *corev1.Pod {
	p := servingPod(name, true, false)
	p.Spec.Volumes = []corev1.Volume{volume}
	p.Spec.Containers = []corev1.Container{{Name: "vllm",
		VolumeMounts: []corev1.VolumeMount{{Name: volume.Name, MountPath: mountPath}}}}
	return p
}

// memoryDir is an emptyDir of medium Memory, of sizeLimit where it is not
// "".
func memoryDir(sizeLimit string) corev1.Volume {
	ed := &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}
	if sizeLimit != "" {
		q := resource.MustParse(sizeLimit)
		ed.SizeLimit = &q
	}
	return corev1.Volume{Name: "shm", VolumeSource: corev1.VolumeSource{EmptyDir: ed}}
}

// The /dev/shm mount is read from the Pod's spec: a memory emptyDir with
// its sizeLimit, one with none, a disk emptyDir or one mounted elsewhere
// (no memory /dev/shm), and a Pod with no container listed, as the capacity
// planner makes them from series, which is not known.
func TestPodDevShm(t *testing.T) {
	disk := corev1.Volume{Name: "shm", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
	for name, tc := range map[string]struct {
		pod  *corev1.Pod
		want devShm
	}{
		"memory, 16Gi":      {shmPod("a", memoryDir("16Gi"), "/dev/shm"), devShm{known: true, memory: true, sizeLimit: 16 << 30}},
		"memory, no limit":  {shmPod("b", memoryDir(""), "/dev/shm/"), devShm{known: true, memory: true}},
		"disk emptyDir":     {shmPod("c", disk, "/dev/shm"), devShm{known: true}},
		"mounted elsewhere": {shmPod("d", memoryDir("16Gi"), "/cache"), devShm{known: true}},
		"no container":      {servingPod("e", true, false), devShm{}},
	} {
		assert.Equal(t, tc.want, podDevShm(tc.pod), name)
	}
}

// The collector reads it per cycle from the listing; a Pod the listing
// does not hold is not known.
func TestDevShmOf_FromTheListing(t *testing.T) {
	c := collectorWithPods(t, shmPod("engine-0", memoryDir("112Gi"), "/dev/shm"))
	ctx := context.Background()
	assert.Equal(t, devShm{known: true, memory: true, sizeLimit: 112 << 30}, c.devShmOf(ctx, "tenant", "engine-0"))
	assert.Equal(t, devShm{}, c.devShmOf(ctx, "tenant", "absent"))
}

// Through the real parse path: a pod that states a tier carries its
// /dev/shm mount on its row; the same pod with no tier carries none (the
// negative control: nothing is read or recorded without a tier).
func TestDevShm_OnTheRowBesideATier(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	pod := shmPod(presencePod, memoryDir("16Gi"), "/dev/shm")
	pod.Namespace = bridgeNS
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()
	q := registration.QueryKVOffloadConfigInfo

	got := collectParsed(t, map[string]model.Value{q: model.Vector{tierInfo("0:primary", "1000", "8000", 1)}}, nil, reader)
	assert.Equal(t, 8000.0, got.KVTierBytes)
	assert.True(t, got.DevShmKnown)
	assert.True(t, got.DevShmMemory)
	assert.Equal(t, float64(16<<30), got.DevShmSizeLimit)

	none := collectParsed(t, nil, nil, reader)
	assert.Zero(t, none.KVTierBytes)
	assert.False(t, none.DevShmKnown)
	assert.False(t, none.DevShmMemory)
	assert.Zero(t, none.DevShmSizeLimit)
}
