package config

import (
	"log"
	"os"
	"strconv"
)

type ZegoConfig struct {
	AppID        uint32
	ServerSecret string
	Configured   bool
}

var Zego ZegoConfig

func InitZegoCloud() {
	appIDStr := os.Getenv("ZEGO_APP_ID")
	secret := os.Getenv("ZEGO_SERVER_SECRET")

	if appIDStr == "" || secret == "" {
		log.Println("Warning: ZegoCloud credentials missing in env")
		Zego = ZegoConfig{Configured: false}
		return
	}

	appID64, err := strconv.ParseUint(appIDStr, 10, 32)
	if err != nil {
		log.Printf("Warning: Invalid ZEGO_APP_ID format: %v\n", err)
		Zego = ZegoConfig{Configured: false}
		return
	}

	// Zego ServerSecret generally 32 characters ka hota hai
	isValidSecret := len(secret) == 32

	Zego = ZegoConfig{
		AppID:        uint32(appID64),
		ServerSecret: secret,
		Configured:   appID64 > 0 && isValidSecret,
	}

	if Zego.Configured {
		log.Printf("ZegoCloud configured successfully (AppID: %d)\n", Zego.AppID)
	} else {
		log.Println("Warning: ZegoCloud ServerSecret must be 32 characters")
	}
}
