package awscloud

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"

	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
)

// Network gives access to the route tables of a VPC.
type Network struct {
	client ec2API
	vpc    string
	subnet string
}

type ec2API interface {
	ec2.DescribeRouteTablesAPIClient
	ec2.DescribeSubnetsAPIClient
	ec2.DescribeTransitGatewayVpcAttachmentsAPIClient
	CreateRoute(context.Context, *ec2.CreateRouteInput, ...func(*ec2.Options)) (*ec2.CreateRouteOutput, error)
	ReplaceRoute(context.Context, *ec2.ReplaceRouteInput, ...func(*ec2.Options)) (*ec2.ReplaceRouteOutput, error)
}

// NewNetwork returns the Network of the VPC that the given node is in.
func NewNetwork(client ec2API, node cloud.Node) *Network {
	return &Network{client: client, vpc: node.Network, subnet: node.Subnet}
}

// RouteTables returns the VPC's route tables that are used by subnets, and what
// the node reaches through transit gateways.
func (n *Network) RouteTables(ctx context.Context) ([]cloud.RouteTable, cloud.Remote, error) {
	tables, err := n.describeRouteTables(ctx)
	if err != nil {
		return nil, cloud.Remote{}, err
	}
	subnets, err := n.describeSubnets(ctx)
	if err != nil {
		return nil, cloud.Remote{}, err
	}
	remote, err := n.remote(ctx, tables)
	if err != nil {
		return nil, cloud.Remote{}, err
	}
	tableOf := associations(tables)
	var out []cloud.RouteTable
	for _, t := range tables {
		rt := cloud.RouteTable{ID: aws.ToString(t.RouteTableId), Routes: staticRoutes(t)}
		zones := map[string]bool{}
		for _, s := range subnets {
			if tableOf(aws.ToString(s.SubnetId)) != rt.ID {
				continue
			}
			rt.Zone = aws.ToString(s.AvailabilityZone)
			zones[rt.Zone] = true
			rt.Subnets = append(rt.Subnets, subnetPrefixes(s)...)
		}
		if len(rt.Subnets) == 0 {
			continue
		}
		if len(zones) != 1 {
			rt.Zone = ""
		}
		slices.SortFunc(rt.Subnets, netip.Prefix.Compare)
		out = append(out, rt)
	}
	return out, remote, nil
}

// remote returns what the route table of the node's own subnet sends to transit
// gateways, as the node can forward to nothing else. Answers enter the VPC in
// the subnets that the gateways are attached to, and follow their route tables.
func (n *Network) remote(ctx context.Context, tables []types.RouteTable) (cloud.Remote, error) {
	if n.subnet == "" {
		return cloud.Remote{}, nil
	}
	tableOf := associations(tables)
	var remote cloud.Remote
	gateways := map[string]bool{}
	for _, t := range tables {
		if aws.ToString(t.RouteTableId) != tableOf(n.subnet) {
			continue
		}
		for _, r := range t.Routes {
			dest, ok := destination(r)
			if !ok || r.TransitGatewayId == nil || r.State == types.RouteStateBlackhole {
				continue
			}
			remote.Ranges = append(remote.Ranges, dest)
			gateways[*r.TransitGatewayId] = true
		}
	}
	if len(gateways) == 0 {
		return cloud.Remote{}, nil // and needs no permission to look for attachments
	}

	attached := map[string]bool{}
	pages := ec2.NewDescribeTransitGatewayVpcAttachmentsPaginator(n.client, &ec2.DescribeTransitGatewayVpcAttachmentsInput{
		Filters: append(n.inVPC(),
			types.Filter{Name: aws.String("transit-gateway-id"), Values: slices.Sorted(maps.Keys(gateways))},
			types.Filter{Name: aws.String("state"), Values: []string{
				string(types.TransitGatewayAttachmentStateAvailable), string(types.TransitGatewayAttachmentStateModifying),
			}}),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorCode() == "UnauthorizedOperation" {
			// Routers from before this was needed must go on serving the VPC.
			remote.Err = errors.New("no permission for ec2:DescribeTransitGatewayVpcAttachments")
			return remote, nil
		}
		if err != nil {
			return cloud.Remote{}, fmt.Errorf("looking up transit gateway attachments: %w", err)
		}
		for _, a := range page.TransitGatewayVpcAttachments {
			for _, s := range a.SubnetIds {
				attached[tableOf(s)] = true
			}
		}
	}
	remote.Tables = slices.Sorted(maps.Keys(attached))
	return remote, nil
}

func (n *Network) describeSubnets(ctx context.Context) ([]types.Subnet, error) {
	var out []types.Subnet
	pages := ec2.NewDescribeSubnetsPaginator(n.client, &ec2.DescribeSubnetsInput{Filters: n.inVPC()})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Subnets...)
	}
	return out, nil
}

func (n *Network) describeRouteTables(ctx context.Context) ([]types.RouteTable, error) {
	var out []types.RouteTable
	pages := ec2.NewDescribeRouteTablesPaginator(n.client, &ec2.DescribeRouteTablesInput{Filters: n.inVPC()})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, page.RouteTables...)
	}
	return out, nil
}

func (n *Network) inVPC() []types.Filter {
	return []types.Filter{{Name: aws.String("vpc-id"), Values: []string{n.vpc}}}
}

// associations returns a function that returns the ID of the route table that
// the subnet with a given ID uses.
func associations(tables []types.RouteTable) func(subnet string) string {
	m := map[string]string{}
	main := ""
	for _, t := range tables {
		if isMain(t) {
			main = aws.ToString(t.RouteTableId)
		}
		for _, a := range t.Associations {
			if a.SubnetId != nil {
				m[*a.SubnetId] = aws.ToString(t.RouteTableId)
			}
		}
	}
	return func(subnet string) string {
		if id, ok := m[subnet]; ok {
			return id
		}
		return main // of the VPC, for subnets without one of their own
	}
}

func isMain(t types.RouteTable) bool {
	return slices.ContainsFunc(t.Associations, func(a types.RouteTableAssociation) bool { return aws.ToBool(a.Main) })
}

func subnetPrefixes(s types.Subnet) []netip.Prefix {
	cidrs := []string{aws.ToString(s.CidrBlock)}
	for _, a := range s.Ipv6CidrBlockAssociationSet {
		if a.Ipv6CidrBlockState != nil && a.Ipv6CidrBlockState.State == types.SubnetCidrBlockStateCodeAssociated {
			cidrs = append(cidrs, aws.ToString(a.Ipv6CidrBlock))
		}
	}
	var out []netip.Prefix
	for _, c := range cidrs {
		p, err := netip.ParsePrefix(c)
		if err == nil {
			out = append(out, p)
		}
	}
	return out
}

// staticRoutes leaves out propagated routes: they can't be replaced, but a
// static route to the same destination can be created next to them and wins.
func staticRoutes(t types.RouteTable) []cloud.Route {
	var out []cloud.Route
	for _, r := range t.Routes {
		if r.Origin != types.RouteOriginCreateRoute && r.Origin != types.RouteOriginCreateRouteTable {
			continue
		}
		dest, ok := destination(r)
		if !ok {
			continue
		}
		out = append(out, cloud.Route{
			Dest:    dest,
			NextHop: aws.ToString(r.NetworkInterfaceId),
			Local:   r.Origin == types.RouteOriginCreateRouteTable,
			Dead:    r.State == types.RouteStateBlackhole,
		})
	}
	return out
}

// destination returns false for a prefix list.
func destination(r types.Route) (netip.Prefix, bool) {
	cidr := aws.ToString(r.DestinationCidrBlock)
	if cidr == "" {
		cidr = aws.ToString(r.DestinationIpv6CidrBlock)
	}
	dest, err := netip.ParsePrefix(cidr)
	return dest, err == nil
}

// SetRoute makes the route to dest in the given table, which must come from
// RouteTables, lead to a network interface.
func (n *Network) SetRoute(ctx context.Context, table cloud.RouteTable, dest netip.Prefix, eni string) error {
	v4, v6 := cidrParams(dest)
	if _, exists := table.Route(dest); exists {
		_, err := n.client.ReplaceRoute(ctx, &ec2.ReplaceRouteInput{
			RouteTableId:             &table.ID,
			DestinationCidrBlock:     v4,
			DestinationIpv6CidrBlock: v6,
			NetworkInterfaceId:       &eni,
		})
		return err
	}
	_, err := n.client.CreateRoute(ctx, &ec2.CreateRouteInput{
		RouteTableId:             &table.ID,
		DestinationCidrBlock:     v4,
		DestinationIpv6CidrBlock: v6,
		NetworkInterfaceId:       &eni,
	})
	return err
}

func cidrParams(p netip.Prefix) (v4, v6 *string) {
	s := p.String()
	if p.Addr().Is4() {
		return &s, nil
	}
	return nil, &s
}
