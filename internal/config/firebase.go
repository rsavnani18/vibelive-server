package config

import (
	"context"
	"log"
	"os"

	"cloud.google.com/go/firestore"
	firebase "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/auth"
	"firebase.google.com/go/v4/db"
	"google.golang.org/api/option"
)

var (
	FirebaseAuth      *auth.Client
	FirestoreClient   *firestore.Client
	RealtimeDBClient  *db.Client
)

func InitFirebase() {
	ctx := context.Background()

	conf := &firebase.Config{
		DatabaseURL: os.Getenv("FIREBASE_DATABASE_URL"),
	}

	var opt option.ClientOption
	credsJSON := os.Getenv("FIREBASE_SERVICE_ACCOUNT_JSON")
	if credsJSON != "" {
		opt = option.WithCredentialsJSON([]byte(credsJSON))
	} else {
		opt = option.WithCredentialsFile("serviceAccountKey.json")
	}

	app, err := firebase.NewApp(ctx, conf, opt)
	if err != nil {
		log.Printf("Firebase App init error: %v\n", err)
		return
	}

	// 1. Auth
	authClient, err := app.Auth(ctx)
	if err != nil {
		log.Printf("Firebase Auth init error: %v\n", err)
	} else {
		FirebaseAuth = authClient
	}

	// 2. Firestore
	fsClient, err := app.Firestore(ctx)
	if err != nil {
		log.Printf("Firestore init error: %v\n", err)
	} else {
		FirestoreClient = fsClient
	}

	// 3. Realtime Database
	if conf.DatabaseURL != "" {
		rtdbClient, err := app.Database(ctx)
		if err != nil {
			log.Printf("Realtime DB init error: %v\n", err)
		} else {
			RealtimeDBClient = rtdbClient
		}
	}

	log.Println("Firebase (Auth, Firestore, RTDB) initialized")
}
