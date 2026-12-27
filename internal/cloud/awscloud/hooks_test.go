package awscloud

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"

	"github.com/FlorinAsavoaie/tailrace/internal/awstest"
	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
)

func TestPrepareTurnsOffSourceDestCheck(t *testing.T) {
	client := ec2.NewFromConfig(awstest.Config(t))
	ctx := t.Context()
	vpc := awstest.Must(client.CreateVpc(ctx, &ec2.CreateVpcInput{CidrBlock: aws.String("10.0.0.0/16")}))(t).Vpc.VpcId
	subnet := awstest.Must(client.CreateSubnet(ctx, &ec2.CreateSubnetInput{VpcId: vpc, CidrBlock: aws.String("10.0.0.0/24")}))(t).Subnet.SubnetId
	eni := awstest.Must(client.CreateNetworkInterface(ctx, &ec2.CreateNetworkInterfaceInput{SubnetId: subnet}))(t).NetworkInterface.NetworkInterfaceId
	check := func() bool {
		out := awstest.Must(client.DescribeNetworkInterfaces(ctx, &ec2.DescribeNetworkInterfacesInput{NetworkInterfaceIds: []string{*eni}}))(t)
		return aws.ToBool(out.NetworkInterfaces[0].SourceDestCheck)
	}
	if !check() {
		t.Fatal("the check is off from the beginning")
	}
	h := NewHooks(client, nil, cloud.Node{NextHop: *eni}, "")
	for range 2 { // as after a restart of the daemon
		if err := h.Prepare(ctx); err != nil {
			t.Fatal(err)
		}
		if check() {
			t.Error("the check is still on")
		}
	}
}

type fakeAutoScaling struct {
	state     types.LifecycleState // empty if the instance is in no group
	err       error                // of completing
	completed *autoscaling.CompleteLifecycleActionInput
}

func (f *fakeAutoScaling) DescribeAutoScalingInstances(_ context.Context, in *autoscaling.DescribeAutoScalingInstancesInput, _ ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingInstancesOutput, error) {
	out := &autoscaling.DescribeAutoScalingInstancesOutput{}
	if f.state != "" {
		out.AutoScalingInstances = []types.AutoScalingInstanceDetails{{
			InstanceId: &in.InstanceIds[0], AutoScalingGroupName: aws.String("routers"), LifecycleState: aws.String(string(f.state)),
		}}
	}
	return out, nil
}

func (f *fakeAutoScaling) CompleteLifecycleAction(_ context.Context, in *autoscaling.CompleteLifecycleActionInput, _ ...func(*autoscaling.Options)) (*autoscaling.CompleteLifecycleActionOutput, error) {
	f.completed = in
	return &autoscaling.CompleteLifecycleActionOutput{}, f.err
}

func TestReadyCompletesLaunchHook(t *testing.T) {
	for name, tc := range map[string]struct {
		hook     string
		fake     fakeAutoScaling
		complete bool
		fail     bool
	}{
		"not configured": {"", fakeAutoScaling{state: types.LifecycleStatePendingWait}, false, false},
		"waiting":        {"ready", fakeAutoScaling{state: types.LifecycleStatePendingWait}, true, false},
		"refused":        {"ready", fakeAutoScaling{state: types.LifecycleStatePendingWait, err: errors.New("no")}, true, true},
		"too early":      {"ready", fakeAutoScaling{state: types.LifecycleStatePending}, false, true},
		"in service":     {"ready", fakeAutoScaling{state: types.LifecycleStateInService}, false, false},
		"no group":       {"ready", fakeAutoScaling{}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			err := NewHooks(nil, &tc.fake, cloud.Node{ID: "i-1"}, tc.hook).Ready(t.Context())
			if (err != nil) != tc.fail {
				t.Errorf("err = %v, want one: %v", err, tc.fail)
			}
			in := tc.fake.completed
			if (in != nil) != tc.complete {
				t.Fatalf("completed %+v, want that: %v", in, tc.complete)
			}
			if in != nil && (*in.AutoScalingGroupName != "routers" || *in.InstanceId != "i-1" || *in.LifecycleHookName != "ready" || *in.LifecycleActionResult != "CONTINUE") {
				t.Errorf("completed the wrong action: %+v", in)
			}
		})
	}
}
