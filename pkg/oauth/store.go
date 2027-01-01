package oauth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

const (
	requestCollectionName = "oauth_authorization_requests"
	codeCollectionName    = "oauth_authorization_codes"
	deviceCollectionName  = "oauth_device_authorizations"

	statusPending  = "pending"
	statusApproved = "approved"
	statusDenied   = "denied"
	statusConsumed = "consumed"
)

// Store persists OAuth requests, one-time codes, and device authorizations.
type Store struct {
	client   *mongo.Client
	requests *mongo.Collection
	codes    *mongo.Collection
	devices  *mongo.Collection
}

type authorizationRequest struct {
	ID                  string        `bson:"_id"`
	RequestID           string        `bson:"request_id"`
	ClientID            string        `bson:"client_id"`
	RedirectURI         string        `bson:"redirect_uri"`
	State               string        `bson:"state"`
	Scope               string        `bson:"scope"`
	CodeChallenge       string        `bson:"code_challenge"`
	CodeChallengeMethod string        `bson:"code_challenge_method"`
	Status              string        `bson:"status"`
	SessionClaims       jwt.MapClaims `bson:"session_claims,omitempty"`
	CreatedAt           time.Time     `bson:"created_at"`
	UpdatedAt           time.Time     `bson:"updated_at"`
	ExpiresAt           time.Time     `bson:"expires_at"`
}

type authorizationCode struct {
	ID                  string        `bson:"_id"`
	CodeHash            string        `bson:"code_hash"`
	RequestID           string        `bson:"request_id"`
	ClientID            string        `bson:"client_id"`
	RedirectURI         string        `bson:"redirect_uri"`
	Scope               string        `bson:"scope"`
	CodeChallenge       string        `bson:"code_challenge"`
	CodeChallengeMethod string        `bson:"code_challenge_method"`
	SessionClaims       jwt.MapClaims `bson:"session_claims"`
	CreatedAt           time.Time     `bson:"created_at"`
	ExpiresAt           time.Time     `bson:"expires_at"`
	ConsumedAt          *time.Time    `bson:"consumed_at,omitempty"`
}

type deviceAuthorization struct {
	ID              string        `bson:"_id"`
	DeviceCodeHash  string        `bson:"device_code_hash"`
	UserCodeHash    string        `bson:"user_code_hash"`
	ClientID        string        `bson:"client_id"`
	Scope           string        `bson:"scope"`
	Status          string        `bson:"status"`
	SessionClaims   jwt.MapClaims `bson:"session_claims,omitempty"`
	IntervalSeconds int64         `bson:"interval_seconds"`
	LastPollAt      *time.Time    `bson:"last_poll_at,omitempty"`
	CreatedAt       time.Time     `bson:"created_at"`
	UpdatedAt       time.Time     `bson:"updated_at"`
	ExpiresAt       time.Time     `bson:"expires_at"`
	ConsumedAt      *time.Time    `bson:"consumed_at,omitempty"`
}

// NewStore constructs a MongoDB OAuth store. A nil client yields an
// uninitialized store whose EnsureIndexes method returns an error.
func NewStore(client *mongo.Client, database string) *Store {
	store := &Store{client: client}
	if client != nil {
		db := client.Database(database)
		store.requests = db.Collection(requestCollectionName)
		store.codes = db.Collection(codeCollectionName)
		store.devices = db.Collection(deviceCollectionName)
	}
	return store
}

// EnsureIndexes creates unique secret/request identifiers and expires_at TTL
// indexes. MongoDB's TTL monitor removes documents asynchronously.
func (s *Store) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.requests == nil || s.codes == nil || s.devices == nil {
		return fmt.Errorf("OAuth store is not initialized with a MongoDB client")
	}
	models := []struct {
		collection *mongo.Collection
		indexes    []mongo.IndexModel
	}{
		{s.requests, []mongo.IndexModel{
			{Keys: bson.D{{Key: "request_id", Value: 1}}, Options: options.Index().SetName("oauth_request_id_unique").SetUnique(true)},
			{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetName("oauth_request_ttl").SetExpireAfterSeconds(0)},
		}},
		{s.codes, []mongo.IndexModel{
			{Keys: bson.D{{Key: "code_hash", Value: 1}}, Options: options.Index().SetName("oauth_code_hash_unique").SetUnique(true)},
			{Keys: bson.D{{Key: "request_id", Value: 1}}, Options: options.Index().SetName("oauth_code_request_unique").SetUnique(true)},
			{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetName("oauth_code_ttl").SetExpireAfterSeconds(0)},
		}},
		{s.devices, []mongo.IndexModel{
			{Keys: bson.D{{Key: "device_code_hash", Value: 1}}, Options: options.Index().SetName("oauth_device_code_hash_unique").SetUnique(true)},
			{Keys: bson.D{{Key: "user_code_hash", Value: 1}}, Options: options.Index().SetName("oauth_user_code_hash_unique").SetUnique(true)},
			{Keys: bson.D{{Key: "expires_at", Value: 1}}, Options: options.Index().SetName("oauth_device_ttl").SetExpireAfterSeconds(0)},
		}},
	}
	for _, model := range models {
		if _, err := model.collection.Indexes().CreateMany(ctx, model.indexes); err != nil {
			return fmt.Errorf("create indexes for %s: %w", model.collection.Name(), err)
		}
	}
	return nil
}

func (s *Store) createRequest(ctx context.Context, request authorizationRequest) error {
	_, err := s.requests.InsertOne(ctx, request)
	return err
}

func (s *Store) requestByID(ctx context.Context, id string) (authorizationRequest, error) {
	var request authorizationRequest
	err := s.requests.FindOne(ctx, bson.M{"_id": id}).Decode(&request)
	return request, err
}

func (s *Store) createDevice(ctx context.Context, device deviceAuthorization) error {
	_, err := s.devices.InsertOne(ctx, device)
	return err
}

func (s *Store) deviceByUserCodeHash(ctx context.Context, hash string) (deviceAuthorization, error) {
	var device deviceAuthorization
	err := s.devices.FindOne(ctx, bson.M{"user_code_hash": hash}).Decode(&device)
	return device, err
}

func (s *Store) deviceByCodeHash(ctx context.Context, hash string) (deviceAuthorization, error) {
	var device deviceAuthorization
	err := s.devices.FindOne(ctx, bson.M{"_id": hash}).Decode(&device)
	return device, err
}

func (s *Store) codeByHash(ctx context.Context, hash string) (authorizationCode, error) {
	var code authorizationCode
	err := s.codes.FindOne(ctx, bson.M{"_id": hash}).Decode(&code)
	return code, err
}

func (s *Store) decideAuthorization(ctx context.Context, requestID, decision string, claims jwt.MapClaims, code *authorizationCode, now time.Time) (authorizationRequest, error) {
	session, err := s.client.StartSession()
	if err != nil {
		return authorizationRequest{}, fmt.Errorf("start OAuth decision session: %w", err)
	}
	defer session.EndSession(context.Background())
	var result authorizationRequest
	transactionOptions := options.Transaction().SetReadConcern(readconcern.Majority()).SetWriteConcern(writeconcern.Majority())
	_, err = session.WithTransaction(ctx, func(sessionCtx context.Context) (any, error) {
		filter := bson.M{"_id": requestID, "status": statusPending, "expires_at": bson.M{"$gt": now}}
		update := bson.M{"$set": bson.M{"status": decision, "session_claims": claims, "updated_at": now}}
		err := s.requests.FindOneAndUpdate(sessionCtx, filter, update, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&result)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, errAuthorizationNotPending
		}
		if err != nil {
			return nil, fmt.Errorf("update OAuth authorization request: %w", err)
		}
		if code != nil {
			if _, err := s.codes.InsertOne(sessionCtx, *code); err != nil {
				return nil, fmt.Errorf("insert OAuth authorization code: %w", err)
			}
		}
		return nil, nil
	}, transactionOptions)
	if errors.Is(err, errAuthorizationNotPending) {
		return authorizationRequest{}, errAuthorizationNotPending
	}
	if err != nil {
		return authorizationRequest{}, fmt.Errorf("commit OAuth authorization decision: %w", err)
	}
	return result, nil
}

func (s *Store) decideDevice(ctx context.Context, userCodeHash, decision string, claims jwt.MapClaims, now time.Time) error {
	filter := bson.M{"user_code_hash": userCodeHash, "status": statusPending, "expires_at": bson.M{"$gt": now}}
	update := bson.M{"$set": bson.M{"status": decision, "session_claims": claims, "updated_at": now}}
	err := s.devices.FindOneAndUpdate(ctx, filter, update).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return errDeviceNotPending
	}
	if err != nil {
		return fmt.Errorf("update OAuth device decision: %w", err)
	}
	return nil
}

func (s *Store) consumeCode(ctx context.Context, hash, clientID, redirectURI, challenge string, now time.Time) error {
	filter := bson.M{
		"_id": hash, "client_id": clientID, "redirect_uri": redirectURI,
		"code_challenge": challenge, "code_challenge_method": "S256",
		"consumed_at": nil, "expires_at": bson.M{"$gt": now},
	}
	update := bson.M{"$set": bson.M{"consumed_at": now}}
	err := s.codes.FindOneAndUpdate(ctx, filter, update).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return mongo.ErrNoDocuments
	}
	if err != nil {
		return fmt.Errorf("consume OAuth authorization code: %w", err)
	}
	return nil
}

func (s *Store) updateDevicePoll(ctx context.Context, expected deviceAuthorization, slow bool, now time.Time) error {
	filter := bson.M{
		"_id": expected.ID, "status": statusPending, "expires_at": bson.M{"$gt": now},
		"last_poll_at": expected.LastPollAt, "interval_seconds": expected.IntervalSeconds,
	}
	update := bson.M{"$set": bson.M{"last_poll_at": now, "updated_at": now}}
	if slow {
		update["$inc"] = bson.M{"interval_seconds": int64(5)}
	}
	err := s.devices.FindOneAndUpdate(ctx, filter, update).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return errDeviceStateChanged
	}
	if err != nil {
		return fmt.Errorf("update OAuth device poll: %w", err)
	}
	return nil
}

func (s *Store) consumeDevice(ctx context.Context, hash string, now time.Time) (deviceAuthorization, error) {
	filter := bson.M{"_id": hash, "status": statusApproved, "expires_at": bson.M{"$gt": now}}
	update := bson.M{"$set": bson.M{"status": statusConsumed, "consumed_at": now, "last_poll_at": now, "updated_at": now}}
	var device deviceAuthorization
	err := s.devices.FindOneAndUpdate(ctx, filter, update, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&device)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return deviceAuthorization{}, mongo.ErrNoDocuments
	}
	if err != nil {
		return deviceAuthorization{}, fmt.Errorf("consume OAuth device authorization: %w", err)
	}
	return device, nil
}
