package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/ec2"

	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
	"github.com/FlorinAsavoaie/tailrace/internal/cloud/awscloud"
	"github.com/FlorinAsavoaie/tailrace/internal/cluster/dynamostore"
	"github.com/FlorinAsavoaie/tailrace/internal/config"
	"github.com/FlorinAsavoaie/tailrace/internal/controller"
)

const connectTimeout = 30 * time.Second

// platform is everything that depends on the cloud provider.
type platform struct {
	node    cloud.Node
	network controller.Network
	store   controller.Store
	hooks   controller.Hooks
}

// connect sets up the configured provider. This is the only place that has to
// know all of them.
func connect(ctx context.Context, cfg *config.Config) (*platform, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	switch cfg.Provider {
	case config.AWS:
		return connectAWS(ctx, cfg)
	default:
		return nil, errors.New("provider is not implemented")
	}
}

func connectAWS(ctx context.Context, cfg *config.Config) (*platform, error) {
	awsCfg, err := awscloud.LoadConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("loading the SDK's configuration: %w", err)
	}
	node, err := awscloud.DescribeNode(ctx, awsCfg, cfg.Node)
	if err != nil {
		return nil, fmt.Errorf("reading instance metadata: %w", err)
	}
	ec2Client := ec2.NewFromConfig(awsCfg)
	return &platform{
		node:    node,
		network: awscloud.NewNetwork(ec2Client, node.Network),
		store:   dynamostore.New(dynamodb.NewFromConfig(awsCfg), cfg.DynamoDBTable, cfg.Cluster),
		hooks:   awscloud.NewHooks(ec2Client, autoscaling.NewFromConfig(awsCfg), node, cfg.LaunchHook),
	}, nil
}
