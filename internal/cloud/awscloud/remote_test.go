package awscloud

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"

	"github.com/FlorinAsavoaie/tailrace/internal/awstest"
	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
)

// fakeEC2 has a VPC with a subnet for routers, one for servers and two that
// transit gateways are attached to.
type fakeEC2 struct {
	ec2API
	routes      []types.Route // of the routers
	other       []types.Route // of the servers
	secondTable bool          // whether the second attachment subnet has its own
	attachErr   error
	lookedUp    *ec2.DescribeTransitGatewayVpcAttachmentsInput
}

func (f *fakeEC2) DescribeSubnets(context.Context, *ec2.DescribeSubnetsInput, ...func(*ec2.Options)) (*ec2.DescribeSubnetsOutput, error) {
	out := &ec2.DescribeSubnetsOutput{}
	for id, cidr := range map[string]string{"routers": "10.0.0.0/24", "servers": "10.0.1.0/24", "tgw-a": "10.0.2.0/28", "tgw-b": "10.0.2.16/28"} {
		out.Subnets = append(out.Subnets, types.Subnet{SubnetId: &id, CidrBlock: &cidr, AvailabilityZone: aws.String("a")})
	}
	return out, nil
}

func (f *fakeEC2) DescribeRouteTables(context.Context, *ec2.DescribeRouteTablesInput, ...func(*ec2.Options)) (*ec2.DescribeRouteTablesOutput, error) {
	local := types.Route{DestinationCidrBlock: aws.String("10.0.0.0/16"), GatewayId: aws.String("local"), Origin: types.RouteOriginCreateRouteTable, State: types.RouteStateActive}
	table := func(id string, routes []types.Route, subnets ...string) types.RouteTable {
		t := types.RouteTable{RouteTableId: &id, Routes: append([]types.Route{local}, routes...)}
		for _, s := range subnets {
			t.Associations = append(t.Associations, types.RouteTableAssociation{SubnetId: &s})
		}
		return t
	}
	main := table("rtb-main", nil)
	main.Associations = []types.RouteTableAssociation{{Main: aws.Bool(true)}}
	tables := []types.RouteTable{main, table("rtb-routers", f.routes, "routers"), table("rtb-servers", f.other, "servers")}
	if f.secondTable {
		tables = append(tables, table("rtb-tgw-b", nil, "tgw-b"))
	}
	return &ec2.DescribeRouteTablesOutput{RouteTables: tables}, nil
}

func (f *fakeEC2) DescribeTransitGatewayVpcAttachments(_ context.Context, in *ec2.DescribeTransitGatewayVpcAttachmentsInput, _ ...func(*ec2.Options)) (*ec2.DescribeTransitGatewayVpcAttachmentsOutput, error) {
	f.lookedUp = in
	if f.attachErr != nil {
		return nil, f.attachErr
	}
	return &ec2.DescribeTransitGatewayVpcAttachmentsOutput{
		TransitGatewayVpcAttachments: []types.TransitGatewayVpcAttachment{{SubnetIds: []string{"tgw-a", "tgw-b"}}},
	}, nil
}

func to(dest string, target func(*types.Route)) types.Route {
	r := types.Route{DestinationCidrBlock: &dest, Origin: types.RouteOriginCreateRoute, State: types.RouteStateActive}
	if netip.MustParsePrefix(dest).Addr().Is6() {
		r.DestinationCidrBlock, r.DestinationIpv6CidrBlock = nil, &dest
	}
	target(&r)
	return r
}

func transitGateway(r *types.Route) { r.TransitGatewayId = aws.String("tgw-1") }

// otherTargets are routes to everything but a transit gateway that works.
func otherTargets() map[string]types.Route {
	id := aws.String("some-id")
	return map[string]types.Route{
		"peering connection":      to("172.16.0.0/16", func(r *types.Route) { r.VpcPeeringConnectionId = id }),
		"peering connection, v6":  to("2001:db8:1::/48", func(r *types.Route) { r.VpcPeeringConnectionId = id }),
		"internet gateway":        to("0.0.0.0/0", func(r *types.Route) { r.GatewayId = aws.String("igw-1") }),
		"part of the internet":    to("198.51.100.0/24", func(r *types.Route) { r.GatewayId = aws.String("igw-1") }),
		"egress-only gateway":     to("::/0", func(r *types.Route) { r.EgressOnlyInternetGatewayId = id }),
		"NAT gateway":             to("203.0.113.0/24", func(r *types.Route) { r.NatGatewayId = id }),
		"virtual private gateway": to("172.17.0.0/16", func(r *types.Route) { r.GatewayId = aws.String("vgw-1") }),
		"propagated by a VPN": to("172.18.0.0/16", func(r *types.Route) {
			r.GatewayId, r.Origin = aws.String("vgw-1"), types.RouteOriginEnableVgwRoutePropagation
		}),
		"network interface":     to("172.19.0.0/16", func(r *types.Route) { r.NetworkInterfaceId = id }),
		"instance":              to("172.20.0.0/16", func(r *types.Route) { r.InstanceId, r.NetworkInterfaceId = id, id }),
		"firewall endpoint":     to("172.21.0.0/16", func(r *types.Route) { r.GatewayId = aws.String("vpce-1") }),
		"local gateway":         to("172.22.0.0/16", func(r *types.Route) { r.LocalGatewayId = id }),
		"carrier gateway":       to("172.23.0.0/16", func(r *types.Route) { r.CarrierGatewayId = id }),
		"Cloud WAN":             to("172.24.0.0/16", func(r *types.Route) { r.CoreNetworkArn = id }),
		"deleted gateway":       to("172.25.0.0/16", func(r *types.Route) { transitGateway(r); r.State = types.RouteStateBlackhole }),
		"S3 prefix list":        {DestinationPrefixListId: id, GatewayId: aws.String("vpce-1"), Origin: types.RouteOriginCreateRoute, State: types.RouteStateActive},
		"transit gateway, list": {DestinationPrefixListId: id, TransitGatewayId: aws.String("tgw-1"), Origin: types.RouteOriginCreateRoute, State: types.RouteStateActive},
	}
}

func (f *fakeEC2) read(t *testing.T) ([]cloud.RouteTable, cloud.Remote) {
	t.Helper()
	tables, remote, err := NewNetwork(f, cloud.Node{Network: "vpc-1", Subnet: "routers"}).RouteTables(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return tables, remote
}

// wantOnlySubnets checks that no route made it into what the tables serve.
func wantOnlySubnets(t *testing.T, tables []cloud.RouteTable) {
	t.Helper()
	var got []string
	for _, rt := range tables {
		for _, p := range rt.Subnets {
			got = append(got, p.String())
		}
	}
	slices.Sort(got)
	if want := []string{"10.0.0.0/24", "10.0.1.0/24", "10.0.2.0/28", "10.0.2.16/28"}; !slices.Equal(got, want) {
		t.Errorf("subnets = %v, want %v", got, want)
	}
}

func TestOtherRoutesAreNotRemote(t *testing.T) {
	for name, route := range otherTargets() {
		t.Run(name, func(t *testing.T) {
			f := &fakeEC2{routes: []types.Route{route}, other: []types.Route{route}}
			tables, remote := f.read(t)
			if len(remote.Ranges) != 0 || len(remote.Tables) != 0 || remote.Err != nil {
				t.Errorf("remote = %+v, want nothing", remote)
			}
			if f.lookedUp != nil {
				t.Error("looked for attachments, which takes a permission, without need")
			}
			wantOnlySubnets(t, tables)
		})
	}
}

func TestRemoteAmongOtherRoutes(t *testing.T) {
	f := &fakeEC2{other: []types.Route{to("10.9.0.0/16", transitGateway)}} // which the routers can't reach
	for _, r := range otherTargets() {
		f.routes = append(f.routes, r)
	}
	f.routes = append(f.routes, to("10.1.0.0/16", transitGateway), to("2001:db8:2::/48", transitGateway))
	tables, remote := f.read(t)
	if want := []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16"), netip.MustParsePrefix("2001:db8:2::/48")}; !slices.Equal(remote.Ranges, want) {
		t.Errorf("ranges = %v, want %v", remote.Ranges, want)
	}
	if want := []string{"rtb-main"}; !slices.Equal(remote.Tables, want) || remote.Err != nil {
		t.Errorf("remote = %+v, want tables %v", remote, want)
	}
	wantOnlySubnets(t, tables)
}

func TestRemoteWithSeveralTables(t *testing.T) {
	f := &fakeEC2{routes: []types.Route{to("10.1.0.0/16", transitGateway)}, secondTable: true}
	if _, remote := f.read(t); !slices.Equal(remote.Tables, []string{"rtb-main", "rtb-tgw-b"}) {
		t.Errorf("tables = %v, want both", remote.Tables)
	}
}

func TestLookingUpAttachmentsFails(t *testing.T) {
	f := &fakeEC2{
		routes:    []types.Route{to("10.1.0.0/16", transitGateway)},
		attachErr: &smithy.GenericAPIError{Code: "UnauthorizedOperation"},
	}
	tables, remote := f.read(t)
	if remote.Err == nil || len(tables) != 3 {
		t.Errorf("got %d tables and %+v, want the VPC's 3 and an error only about the rest", len(tables), remote)
	}
	// This may pass, so nothing must be withdrawn.
	f.attachErr = errors.New("timeout")
	if _, _, err := NewNetwork(f, cloud.Node{Network: "vpc-1", Subnet: "routers"}).RouteTables(t.Context()); err == nil {
		t.Error("no error")
	}
}

func TestRemoteOnAWS(t *testing.T) {
	client := ec2.NewFromConfig(awstest.Config(t))
	ctx := t.Context()
	newVPC := func(cidr string) *string {
		return awstest.Must(client.CreateVpc(ctx, &ec2.CreateVpcInput{CidrBlock: &cidr}))(t).Vpc.VpcId
	}
	vpc, peer := newVPC("10.0.0.0/16"), newVPC("10.3.0.0/16")
	subnet := func(cidr string) string {
		id := *awstest.Must(client.CreateSubnet(ctx, &ec2.CreateSubnetInput{VpcId: vpc, CidrBlock: &cidr}))(t).Subnet.SubnetId
		return id
	}
	table := func(subnet string) *string {
		id := awstest.Must(client.CreateRouteTable(ctx, &ec2.CreateRouteTableInput{VpcId: vpc}))(t).RouteTable.RouteTableId
		awstest.Must(client.AssociateRouteTable(ctx, &ec2.AssociateRouteTableInput{RouteTableId: id, SubnetId: &subnet}))(t)
		return id
	}
	routers, attachment := subnet("10.0.0.0/24"), subnet("10.0.1.0/28")
	routersTable, attachmentTable := table(routers), table(attachment)
	gateway := func() *string {
		id := awstest.Must(client.CreateTransitGateway(ctx, &ec2.CreateTransitGatewayInput{}))(t).TransitGateway.TransitGatewayId
		return id
	}
	attach := func(gateway *string, subnet string) {
		awstest.Must(client.CreateTransitGatewayVpcAttachment(ctx, &ec2.CreateTransitGatewayVpcAttachmentInput{
			TransitGatewayId: gateway, VpcId: vpc, SubnetIds: []string{subnet},
		}))(t)
	}
	tgw := gateway()
	attach(tgw, attachment)
	attach(gateway(), routers) // no route leads to this one

	internet := awstest.Must(client.CreateInternetGateway(ctx, &ec2.CreateInternetGatewayInput{}))(t).InternetGateway.InternetGatewayId
	awstest.Must(client.AttachInternetGateway(ctx, &ec2.AttachInternetGatewayInput{InternetGatewayId: internet, VpcId: vpc}))(t)
	peering := awstest.Must(client.CreateVpcPeeringConnection(ctx, &ec2.CreateVpcPeeringConnectionInput{VpcId: vpc, PeerVpcId: peer}))(t).VpcPeeringConnection.VpcPeeringConnectionId
	for _, r := range []*ec2.CreateRouteInput{
		{DestinationCidrBlock: aws.String("0.0.0.0/0"), GatewayId: internet},
		{DestinationCidrBlock: aws.String("10.3.0.0/16"), VpcPeeringConnectionId: peering},
		{DestinationCidrBlock: aws.String("10.1.0.0/16"), TransitGatewayId: tgw},
	} {
		r.RouteTableId = routersTable
		awstest.Must(client.CreateRoute(ctx, r))(t)
	}

	_, remote, err := NewNetwork(client, cloud.Node{Network: *vpc, Subnet: routers}).RouteTables(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16")}; !slices.Equal(remote.Ranges, want) || !slices.Equal(remote.Tables, []string{*attachmentTable}) {
		t.Errorf("remote = %+v, want ranges %v through %s", remote, want, *attachmentTable)
	}
}
