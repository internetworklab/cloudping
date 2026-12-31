package main

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func main() {
	uri := flag.String("uri", "", "temporary MongoDB URI")
	timeout := flag.Duration("timeout", 60*time.Second, "replica set startup timeout")
	flag.Parse()
	if *uri == "" {
		fmt.Fprintln(os.Stderr, "MongoDB URI is required")
		os.Exit(2)
	}
	parsed, err := url.Parse(*uri)
	if err != nil || parsed.Host == "" {
		fmt.Fprintln(os.Stderr, "invalid MongoDB URI")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(*uri))
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect MongoDB: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()
	admin := client.Database("admin")
	var lastErr error
	for {
		if ctx.Err() != nil {
			fmt.Fprintf(os.Stderr, "MongoDB replica set did not become ready: %v (last command error: %v)\n", ctx.Err(), lastErr)
			os.Exit(1)
		}
		if pingErr := admin.RunCommand(ctx, bson.D{{Key: "ping", Value: 1}}).Err(); pingErr == nil {
			var status struct {
				MyState int `bson:"myState"`
			}
			statusErr := admin.RunCommand(ctx, bson.D{{Key: "replSetGetStatus", Value: 1}}).Decode(&status)
			if statusErr == nil && status.MyState == 1 {
				fmt.Println("MongoDB replica set primary is ready")
				return
			}
			if statusErr != nil {
				lastErr = statusErr
				config := bson.D{
					{Key: "_id", Value: "rs0"},
					{Key: "members", Value: bson.A{bson.D{{Key: "_id", Value: 0}, {Key: "host", Value: parsed.Host}}}},
				}
				if initErr := admin.RunCommand(ctx, bson.D{{Key: "replSetInitiate", Value: config}}).Err(); initErr != nil {
					lastErr = initErr
				}
			}
		} else {
			lastErr = pingErr
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}
