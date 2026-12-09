package tag_replacements

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"weka-deployment/common"

	"github.com/weka/go-cloud-lib/logging"
	"github.com/weka/go-cloud-lib/protocol"
)

// The tag must mirror only the latest scale down run: scale_up creates a replacement for every id in it.
// Matched by IP: HgInstance.Id is not the scale set instance id.
func getReplaceTagValue(instances []protocol.HgInstance, failedToDeactivate []protocol.HgInstance) string {
	failedIps := make(map[string]bool, len(failedToDeactivate))
	for _, instance := range failedToDeactivate {
		// a VM without a NIC has no IP to match
		if instance.PrivateIp != "" {
			failedIps[instance.PrivateIp] = true
		}
	}

	var ids []string
	for _, instance := range instances {
		if failedIps[instance.PrivateIp] {
			ids = append(ids, instance.Id)
		}
	}
	slices.Sort(ids)
	return strings.Join(ids, ",")
}

func TagReplacements(ctx context.Context, vmssParams *common.ScaleSetParams, failedToDeactivate []protocol.HgInstance) (string, error) {
	logger := logging.LoggerFromCtx(ctx)

	scaleSet, err := common.GetScaleSetOrNil(ctx, vmssParams.SubscriptionId, vmssParams.ResourceGroupName, vmssParams.ScaleSetName)
	if err != nil {
		return "", fmt.Errorf("cannot get vmss %s: %w", vmssParams.ScaleSetName, err)
	}
	if scaleSet == nil {
		return "", fmt.Errorf("vmss %s is not found", vmssParams.ScaleSetName)
	}

	desired := ""
	if len(failedToDeactivate) > 0 {
		instances, err := common.GetScaleSetInstancesInfo(ctx, vmssParams)
		if err != nil {
			return "", err
		}
		desired = getReplaceTagValue(instances, failedToDeactivate)
	}

	current := ""
	if v := scaleSet.Tags[common.WekaReplaceTagKey]; v != nil {
		current = *v
	}
	if desired == current {
		return desired, nil
	}

	if desired == "" {
		// delete by name/value: the value is what the tag holds now
		err = common.UpdateScaleSetTag(ctx, vmssParams.SubscriptionId, vmssParams.ResourceGroupName, vmssParams.ScaleSetName, common.WekaReplaceTagKey, current, true)
	} else {
		err = common.UpdateScaleSetTag(ctx, vmssParams.SubscriptionId, vmssParams.ResourceGroupName, vmssParams.ScaleSetName, common.WekaReplaceTagKey, desired, false)
	}
	if err != nil {
		return current, err
	}
	if desired == "" {
		logger.Info().Msgf("Removed %s tag from vmss %s (was: %s)", common.WekaReplaceTagKey, vmssParams.ScaleSetName, current)
	} else {
		logger.Info().Msgf("Set %s tag on vmss %s: %s", common.WekaReplaceTagKey, vmssParams.ScaleSetName, desired)
	}
	return desired, nil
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

	toReplace, err := TagReplacements(ctx, vmssParams, scaleResponse.FailedToDeactivate)
	if err != nil {
		// terminate already ran: do not fail the Logic App run over a tag
		logger.Error().Err(err).Send()
	}
	common.WriteSuccessResponse(w, fmt.Sprintf("instance ids to replace: [%s]", toReplace))
}
