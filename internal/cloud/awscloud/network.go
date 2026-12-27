package awscloud

import (
	"context"
	"net/netip"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
)

// Network gives access to the route tables of a VPC.
type Network struct {
	client *ec2.Client
	vpc    string
}

// NewNetwork returns the Network of the VPC with the given ID.
func NewNetwork(client *ec2.Client, vpc string) *Network { return &Network{client: client, vpc: vpc} }

// RouteTables returns the VPC's route tables that are used by subnets.
func (n *Network) RouteTables(ctx context.Context) ([]cloud.RouteTable, error) {
	tables, err := n.describeRouteTables(ctx)
	if err != nil {
		return nil, err
	}
	subnets, err := n.describeSubnets(ctx)
	if err != nil {
		return nil, err
	}
	explicit := associations(tables)
	var out []cloud.RouteTable
	for _, t := range tables {
		rt := cloud.RouteTable{ID: aws.ToString(t.RouteTableId), Routes: staticRoutes(t)}
		zones := map[string]bool{}
		for _, s := range subnets {
			// Subnets without a route table of their own use the VPC's main one.
			table, ok := explicit[aws.ToString(s.SubnetId)]
			if table != rt.ID && (ok || !isMain(t)) {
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
	return out, nil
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

// associations maps subnets to the route table explicitly assigned to them.
func associations(tables []types.RouteTable) map[string]string {
	m := map[string]string{}
	for _, t := range tables {
		for _, a := range t.Associations {
			if a.SubnetId != nil {
				m[*a.SubnetId] = aws.ToString(t.RouteTableId)
			}
		}
	}
	return m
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
		cidr := aws.ToString(r.DestinationCidrBlock)
		if cidr == "" {
			cidr = aws.ToString(r.DestinationIpv6CidrBlock)
		}
		dest, err := netip.ParsePrefix(cidr)
		if err != nil {
			continue // prefix list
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
