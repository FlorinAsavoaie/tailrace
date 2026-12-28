// Package awscloud implements package cloud's model for AWS: route tables are
// those of VPCs, zones are availability zones, and next hops are network
// interfaces.
package awscloud

import (
	"context"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"

	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
)

// LoadConfig loads the SDK's configuration from its usual sources. The region
// defaults to the one this instance is in.
func LoadConfig(ctx context.Context) (aws.Config, error) {
	return config.LoadDefaultConfig(ctx, config.WithEC2IMDSRegion())
}

// DescribeNode fills in what is empty in node with what the instance metadata
// service knows about this instance.
func DescribeNode(ctx context.Context, cfg aws.Config, node cloud.Node) (cloud.Node, error) {
	client := imds.NewFromConfig(cfg)
	fill := func(dst *string, path string) error {
		if *dst != "" {
			return nil
		}
		out, err := client.GetMetadata(ctx, &imds.GetMetadataInput{Path: path})
		if err != nil {
			return err
		}
		defer func() { _ = out.Content.Close() }()
		b, err := io.ReadAll(out.Content)
		*dst = strings.TrimSpace(string(b))
		return err
	}
	if err := fill(&node.ID, "instance-id"); err != nil {
		return cloud.Node{}, err
	}
	if err := fill(&node.Zone, "placement/availability-zone"); err != nil {
		return cloud.Node{}, err
	}
	if node.NextHop != "" && node.Network != "" {
		return node, nil // may be no instance at all, so do without the subnet
	}
	var mac string
	if err := fill(&mac, "mac"); err != nil {
		return cloud.Node{}, err
	}
	if err := fill(&node.NextHop, "network/interfaces/macs/"+mac+"/interface-id"); err != nil {
		return cloud.Node{}, err
	}
	if err := fill(&node.Network, "network/interfaces/macs/"+mac+"/vpc-id"); err != nil {
		return cloud.Node{}, err
	}
	if err := fill(&node.Subnet, "network/interfaces/macs/"+mac+"/subnet-id"); err != nil {
		return cloud.Node{}, err
	}
	return node, nil
}
