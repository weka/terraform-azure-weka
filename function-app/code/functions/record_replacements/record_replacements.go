package record_replacements

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"weka-deployment/common"

	"github.com/weka/go-cloud-lib/logging"
	"github.com/weka/go-cloud-lib/protocol"
)

// RecordReplacements records the backends the latest scale down run refused to deactivate in the replacements blob.
// The list mirrors only that run: a backend drops out as soon as weka deactivates it.
func RecordReplacements(ctx context.Context, vmssParams *common.ScaleSetParams, replacementsParams common.BlobObjParams, failedToDeactivate []protocol.HgInstance) ([]common.ReplacementInstance, error) {
	logger := logging.LoggerFromCtx(ctx)

	refused := []common.ReplacementInstance{}
	if len(failedToDeactivate) > 0 {
		instances, err := common.GetScaleSetInstancesInfo(ctx, vmssParams)
		if err != nil {
			return nil, fmt.Errorf("cannot get vmss %s instances: %w", vmssParams.ScaleSetName, err)
		}
		refused = common.GetRefusedReplacements(instances, failedToDeactivate)
	}

	current, err := common.ReadReplacements(ctx, replacementsParams)
	if err != nil {
		return nil, err
	}
	if slices.Equal(current.Refused, refused) {
		return refused, nil
	}

	current.Refused = refused
	if err := common.WriteReplacements(ctx, replacementsParams, current); err != nil {
		return nil, err
	}
	logger.Info().Msgf("backends to replace changed to %v", refused)
	return refused, nil
}

func Handler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := logging.LoggerFromCtx(ctx)

	var invokeRequest common.InvokeRequest
	if err := json.NewDecoder(r.Body).Decode(&invokeRequest); err != nil {
		logger.Error().Msg("Bad request")
		common.WriteErrorResponse(w, err)
		return
	}

	var reqData map[string]interface{}
	if err := json.Unmarshal(invokeRequest.Data["req"], &reqData); err != nil {
		logger.Error().Msg("Bad request")
		common.WriteErrorResponse(w, err)
		return
	}

	var scaleResponse protocol.ScaleResponse
	if err := json.Unmarshal([]byte(reqData["Body"].(string)), &scaleResponse); err != nil {
		logger.Error().Msgf("Failed to parse scaleResponse: %s", reqData["Body"].(string))
		common.WriteErrorResponse(w, err)
		return
	}

	vmssParams := &common.ScaleSetParams{
		SubscriptionId:    os.Getenv("SUBSCRIPTION_ID"),
		ResourceGroupName: os.Getenv("RESOURCE_GROUP_NAME"),
		ScaleSetName:      common.GetVmScaleSetName(os.Getenv("PREFIX"), os.Getenv("CLUSTER_NAME")),
		Flexible:          false,
	}
	replacementsParams := common.BlobObjParams{
		StorageName:   os.Getenv("STATE_STORAGE_NAME"),
		ContainerName: os.Getenv("STATE_CONTAINER_NAME"),
		BlobName:      common.ReplacementsBlobName,
	}

	refused, err := RecordReplacements(ctx, vmssParams, replacementsParams, scaleResponse.FailedToDeactivate)
	if err != nil {
		logger.Error().Err(err).Send()
		common.WriteErrorResponse(w, err)
		return
	}
	common.WriteSuccessResponse(w, fmt.Sprintf("backends to replace (%d): %v", len(refused), refused))
}
