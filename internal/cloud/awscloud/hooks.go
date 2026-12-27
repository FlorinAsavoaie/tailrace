package awscloud

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
)

// Hooks does what AWS needs at certain points of a router's life.
type Hooks struct {
	ec2         *ec2.Client
	autoScaling autoScalingAPI
	node        cloud.Node
	launchHook  string
}

type autoScalingAPI interface {
	DescribeAutoScalingInstances(context.Context, *autoscaling.DescribeAutoScalingInstancesInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingInstancesOutput, error)
	CompleteLifecycleAction(context.Context, *autoscaling.CompleteLifecycleActionInput, ...func(*autoscaling.Options)) (*autoscaling.CompleteLifecycleActionOutput, error)
}

// NewHooks returns the Hooks of the given node. launchHook is the name of the
// lifecycle hook with which its Auto Scaling group waits for new routers, or
// empty if there is none.
func NewHooks(ec2Client *ec2.Client, autoScaling autoScalingAPI, node cloud.Node, launchHook string) *Hooks {
	return &Hooks{ec2: ec2Client, autoScaling: autoScaling, node: node, launchHook: launchHook}
}

// Prepare turns off the source/destination check of the network interface that
// routes lead to. A launch template can't, so in an Auto Scaling group it is on.
func (h *Hooks) Prepare(ctx context.Context) error {
	_, err := h.ec2.ModifyNetworkInterfaceAttribute(ctx, &ec2.ModifyNetworkInterfaceAttributeInput{
		NetworkInterfaceId: &h.node.NextHop,
		SourceDestCheck:    &ec2types.AttributeBooleanValue{Value: aws.Bool(false)},
	})
	if err != nil {
		return fmt.Errorf("turning off the source/destination check of %s: %w", h.node.NextHop, err)
	}
	return nil
}

// Ready lets the Auto Scaling group put this instance into service, if it is
// waiting for that.
func (h *Hooks) Ready(ctx context.Context) error {
	if h.launchHook == "" {
		return nil
	}
	out, err := h.autoScaling.DescribeAutoScalingInstances(ctx, &autoscaling.DescribeAutoScalingInstancesInput{InstanceIds: []string{h.node.ID}})
	if err != nil {
		return fmt.Errorf("looking up the Auto Scaling group: %w", err)
	}
	if len(out.AutoScalingInstances) == 0 {
		return fmt.Errorf("%s is in no Auto Scaling group", h.node.ID)
	}
	instance := out.AutoScalingInstances[0]
	switch state := types.LifecycleState(aws.ToString(instance.LifecycleState)); state {
	case types.LifecycleStatePending:
		return fmt.Errorf("the Auto Scaling group isn't waiting for %s yet", h.node.ID)
	case types.LifecycleStatePendingWait:
	default:
		return nil // the daemon was restarted, or somebody else completed it
	}
	_, err = h.autoScaling.CompleteLifecycleAction(ctx, &autoscaling.CompleteLifecycleActionInput{
		AutoScalingGroupName:  instance.AutoScalingGroupName,
		InstanceId:            &h.node.ID,
		LifecycleHookName:     &h.launchHook,
		LifecycleActionResult: aws.String("CONTINUE"),
	})
	if err != nil {
		return fmt.Errorf("completing lifecycle hook %s: %w", h.launchHook, err)
	}
	return nil
}
