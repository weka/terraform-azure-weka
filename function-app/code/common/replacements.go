package common

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/weka/go-cloud-lib/instance_refresh"
	"github.com/weka/go-cloud-lib/protocol"
)

const (
	ReplacementsBlobName         = "replacements"
	InstanceRefreshStateBlobName = "instance-refresh-state"
)

type ReplacementInstance struct {
	InstanceId string `json:"instance_id"`
	PrivateIp  string `json:"private_ip"`
}

// Replacements lists the backends scale_up creates an extra instance for, so weka can deactivate them.
type Replacements struct {
	// Backends the latest scale down run could not deactivate because the remaining capacity cannot hold
	// the filesystems. Rewritten on every run, never appended to.
	Refused   []ReplacementInstance `json:"refused"`
	UpdatedAt time.Time             `json:"updated_at"`
}

func IsBlobNotFound(err error) bool {
	var responseErr *azcore.ResponseError
	return errors.As(err, &responseErr) && responseErr.ErrorCode == "BlobNotFound"
}

// ReadReplacements returns an empty list when the blob does not exist yet.
func ReadReplacements(ctx context.Context, p BlobObjParams) (r Replacements, err error) {
	data, err := ReadBlobObject(ctx, p)
	if IsBlobNotFound(err) {
		return Replacements{}, nil
	}
	if err != nil {
		return r, fmt.Errorf("cannot read %s blob: %w", p.BlobName, err)
	}
	if err = json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("cannot unmarshal %s blob: %w", p.BlobName, err)
	}
	return r, nil
}

func WriteReplacements(ctx context.Context, p BlobObjParams, r Replacements) error {
	r.UpdatedAt = time.Now().UTC()
	data, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("cannot marshal %s blob: %w", p.BlobName, err)
	}
	return WriteBlobObject(ctx, p, data)
}

// GetRefusedReplacements maps the backends weka refused to deactivate to scale set instances.
// Matched by IP: HgInstance.Id in the scale response is not the scale set instance id.
func GetRefusedReplacements(instances, failedToDeactivate []protocol.HgInstance) []ReplacementInstance {
	failedIps := make(map[string]bool, len(failedToDeactivate))
	for _, instance := range failedToDeactivate {
		if instance.PrivateIp != "" {
			failedIps[instance.PrivateIp] = true
		}
	}

	refused := []ReplacementInstance{}
	for _, instance := range instances {
		if instance.PrivateIp != "" && failedIps[instance.PrivateIp] {
			refused = append(refused, ReplacementInstance{InstanceId: instance.Id, PrivateIp: instance.PrivateIp})
		}
	}
	// stable order, so an unchanged list compares equal; numeric for uniform instance ids
	slices.SortFunc(refused, func(a, b ReplacementInstance) int {
		return cmp.Or(cmp.Compare(len(a.InstanceId), len(b.InstanceId)), cmp.Compare(a.InstanceId, b.InstanceId))
	})
	return refused
}

// MaxConcurrentReplacements is 0 (replacements disabled) when MAX_CONCURRENT_REPLACEMENTS is unset or invalid.
func MaxConcurrentReplacements() int {
	n, err := strconv.Atoi(os.Getenv("MAX_CONCURRENT_REPLACEMENTS"))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// ReplacementsToAdd is the number of instances scale_up adds above the desired size.
func ReplacementsToAdd(r Replacements, maxConcurrent int) int {
	return min(len(r.Refused), max(maxConcurrent, 0))
}

// IsInstanceRefreshInProgress reports false when no refresh was ever started.
func IsInstanceRefreshInProgress(ctx context.Context, p BlobObjParams) (bool, error) {
	data, err := ReadBlobObject(ctx, p)
	if IsBlobNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot read %s blob: %w", p.BlobName, err)
	}
	var state protocol.InstanceRefreshState
	if err = json.Unmarshal(data, &state); err != nil {
		return false, fmt.Errorf("cannot unmarshal %s blob: %w", p.BlobName, err)
	}
	return instance_refresh.IsInProgress(&state), nil
}

// ReplacementsStatus is what the vmss status reports about replacements.
type ReplacementsStatus struct {
	Refused        []ReplacementInstance `json:"refused"`
	DesiredSize    int                   `json:"desired_size"`
	TargetCapacity int                   `json:"target_capacity"`
	// why no instance is added although backends are refused
	Reason string `json:"reason,omitempty"`
}

// PlanReplacements returns the refused backends and how many instances scale_up adds above the desired size for them.
// It adds nothing on any read error (scale up never shrinks the vmss, so 0 is always safe), and while an instance
// refresh runs: the refresh owns the desired size and expects exact instance counts.
func PlanReplacements(ctx context.Context, storageName, containerName string) (r Replacements, toAdd int, reason string) {
	r, err := ReadReplacements(ctx, BlobObjParams{StorageName: storageName, ContainerName: containerName, BlobName: ReplacementsBlobName})
	if err != nil {
		return r, 0, err.Error()
	}
	if len(r.Refused) == 0 {
		return r, 0, ""
	}

	maxConcurrent := MaxConcurrentReplacements()
	if maxConcurrent == 0 {
		return r, 0, "replacements are disabled (max_concurrent_replacements is 0)"
	}

	refreshing, err := IsInstanceRefreshInProgress(ctx, BlobObjParams{StorageName: storageName, ContainerName: containerName, BlobName: InstanceRefreshStateBlobName})
	if err != nil {
		return r, 0, fmt.Sprintf("cannot tell whether an instance refresh is in progress: %v", err)
	}
	if refreshing {
		return r, 0, "instance refresh in progress"
	}
	return r, ReplacementsToAdd(r, maxConcurrent), ""
}

// GetReplacementsStatus reports the capacity scale_up targets for the backends vmss.
func GetReplacementsStatus(ctx context.Context, storageName, containerName string, state protocol.ClusterState) ReplacementsStatus {
	r, toAdd, reason := PlanReplacements(ctx, storageName, containerName)
	if !state.Clusterized && len(r.Refused) > 0 {
		toAdd, reason = 0, "cluster is not clusterized yet"
	}
	if r.Refused == nil {
		r.Refused = []ReplacementInstance{} // [] rather than null before the first refusal
	}
	return ReplacementsStatus{
		Refused:        r.Refused,
		DesiredSize:    state.DesiredSize,
		TargetCapacity: state.DesiredSize + toAdd,
		Reason:         reason,
	}
}
