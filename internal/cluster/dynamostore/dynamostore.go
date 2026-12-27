// Package dynamostore keeps the state of a cluster in a DynamoDB table with the
// string keys "cluster" (partition) and "id" (sort).
package dynamostore

import (
	"context"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/FlorinAsavoaie/tailrace/internal/cluster"
)

const (
	memberPrefix = "router#"
	leasePrefix  = "table#"
	// memberExpiry is when DynamoDB may delete the heartbeat of a router that
	// no longer exists. It plays no role in deciding who is alive.
	memberExpiry = 24 * time.Hour
)

// memberRecord is how a cluster.Member is stored. Routers of different versions
// share a table during an upgrade, so attributes must not be renamed.
type memberRecord struct {
	ID          string   `dynamodbav:"-"` // part of the key
	Zone        string   `dynamodbav:"az"`
	Addr        string   `dynamodbav:"addr"`
	Beat        int64    `dynamodbav:"beat"`
	Healthy     bool     `dynamodbav:"healthy"`
	Ready       bool     `dynamodbav:"ready"`
	Leaving     bool     `dynamodbav:"leaving"`
	Serving     []string `dynamodbav:"serving"`
	Unfit       []string `dynamodbav:"unfit"`
	Unreachable []string `dynamodbav:"unreachable"`
}

// leaseRecord is how a cluster.Lease is stored. The same applies.
type leaseRecord struct {
	Table     string `dynamodbav:"-"` // part of the key
	Leader    string `dynamodbav:"leader"`
	Secondary string `dynamodbav:"secondary"`
	Term      int64  `dynamodbav:"term"`
	// DynamoDB's time to live needs seconds since 1970.
	Expires time.Time `dynamodbav:"expires,unixtime"`
}

// Store is the state of one cluster.
type Store struct {
	client  *dynamodb.Client
	table   string
	cluster string
}

// New returns the Store of the named cluster in a DynamoDB table, which several
// clusters can share.
func New(client *dynamodb.Client, table, cluster string) *Store {
	return &Store{client: client, table: table, cluster: cluster}
}

func (s *Store) key(id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"cluster": &types.AttributeValueMemberS{Value: s.cluster},
		"id":      &types.AttributeValueMemberS{Value: id},
	}
}

func (s *Store) item(id string, v any) (map[string]types.AttributeValue, error) {
	item, err := attributevalue.MarshalMap(v)
	if err != nil {
		return nil, err
	}
	maps.Copy(item, s.key(id))
	return item, nil
}

// Heartbeat publishes m.
func (s *Store) Heartbeat(ctx context.Context, m cluster.Member) error {
	item, err := s.item(memberPrefix+m.ID, memberRecord(m))
	if err != nil {
		return err
	}
	if item["expires"], err = attributevalue.Marshal(time.Now().Add(memberExpiry).Unix()); err != nil {
		return err
	}
	_, err = s.client.PutItem(ctx, &dynamodb.PutItemInput{TableName: &s.table, Item: item})
	return err
}

// Leave removes the heartbeat of the given member.
func (s *Store) Leave(ctx context.Context, id string) error {
	_, err := s.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &s.table, Key: s.key(memberPrefix + id)})
	return err
}

// Load returns all heartbeats, and the leases by route table.
func (s *Store) Load(ctx context.Context) ([]cluster.Member, map[string]cluster.Lease, error) {
	var members []cluster.Member
	leases := map[string]cluster.Lease{}
	pages := dynamodb.NewQueryPaginator(s.client, &dynamodb.QueryInput{
		TableName:                 &s.table,
		ConsistentRead:            aws.Bool(true),
		KeyConditionExpression:    aws.String("#c = :c"),
		ExpressionAttributeNames:  map[string]string{"#c": "cluster"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":c": &types.AttributeValueMemberS{Value: s.cluster}},
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, nil, err
		}
		for _, item := range page.Items {
			var id string
			if err := attributevalue.Unmarshal(item["id"], &id); err != nil {
				return nil, nil, err
			}
			if name, ok := strings.CutPrefix(id, memberPrefix); ok {
				m := memberRecord{ID: name}
				if err := attributevalue.UnmarshalMap(item, &m); err != nil {
					return nil, nil, err
				}
				members = append(members, cluster.Member(m))
			} else if name, ok := strings.CutPrefix(id, leasePrefix); ok {
				l := leaseRecord{Table: name}
				if err := attributevalue.UnmarshalMap(item, &l); err != nil {
					return nil, nil, err
				}
				leases[name] = cluster.Lease(l)
			}
		}
	}
	return members, leases, nil
}

// SetLease stores l if the current lease's term is l.Term-1, and reports whether
// it was.
func (s *Store) SetLease(ctx context.Context, l cluster.Lease) (bool, error) {
	item, err := s.item(leasePrefix+l.Table, leaseRecord(l))
	if err != nil {
		return false, err
	}
	in := &dynamodb.PutItemInput{TableName: &s.table, Item: item}
	if l.Term == 1 {
		in.ConditionExpression = aws.String("attribute_not_exists(id)")
	} else {
		old, err := attributevalue.Marshal(l.Term - 1)
		if err != nil {
			return false, err
		}
		in.ConditionExpression = aws.String("term = :old")
		in.ExpressionAttributeValues = map[string]types.AttributeValue{":old": old}
	}
	_, err = s.client.PutItem(ctx, in)
	if _, lost := errors.AsType[*types.ConditionalCheckFailedException](err); lost {
		return false, nil
	}
	return err == nil, err
}
