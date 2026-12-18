package config

import (
	"encoding/json"
	"log"
	"os"
	"strconv"
	"strings"
)

type ZegoConfig struct {
	AppID        uint32
	ServerSecret string
	Secrets      map[uint32]string
	Configured   bool
}

var Zego ZegoConfig

func cleanZegoEnv(key string) string {
	val := strings.TrimSpace(os.Getenv(key))
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		val = strings.TrimSpace(val[1 : len(val)-1])
	}
	return val
}

// SecretByAppID returns the 32-character ServerSecret for a pinned room AppID.
func (z ZegoConfig) SecretByAppID(appID uint32) (string, bool) {
	if appID == 0 {
		return "", false
	}
	if z.Secrets != nil {
		if sec, ok := z.Secrets[appID]; ok && len(sec) == 32 {
			return sec, true
		}
	}
	if z.AppID == appID && len(z.ServerSecret) == 32 {
		return z.ServerSecret, true
	}
	return "", false
}

func InitZegoCloud() {
	secrets := make(map[uint32]string)

	// Optional rotation map: ZEGO_SECRETS_JSON={"1444819622":"32_char_secret",...}
	if rawMap := cleanZegoEnv("ZEGO_SECRETS_JSON"); rawMap != "" {
		var parsed map[string]string
		if err := json.Unmarshal([]byte(rawMap), &parsed); err != nil {
			log.Printf("Warning: Invalid ZEGO_SECRETS_JSON format: %v\n", err)
		} else {
			for k, v := range parsed {
				id64, err := strconv.ParseUint(strings.TrimSpace(k), 10, 32)
				sec := strings.TrimSpace(v)
				if err == nil && id64 > 0 && len(sec) == 32 {
					secrets[uint32(id64)] = sec
				}
			}
		}
	}

	appIDStr := cleanZegoEnv("ZEGO_APP_ID")
	secret := cleanZegoEnv("ZEGO_SERVER_SECRET")

	if appIDStr == "" || secret == "" {
		log.Println("Warning: ZegoCloud credentials missing in env")
		Zego = ZegoConfig{
			Secrets:    secrets,
			Configured: false,
		}
		return
	}

	appID64, err := strconv.ParseUint(appIDStr, 10, 32)
	if err != nil {
		log.Printf("Warning: Invalid ZEGO_APP_ID format: %v\n", err)
		Zego = ZegoConfig{
			Secrets:    secrets,
			Configured: false,
		}
		return
	}

	primaryAppID := uint32(appID64)
	isValidSecret := len(secret) == 32
	if primaryAppID > 0 && isValidSecret {
		secrets[primaryAppID] = secret
	}

	Zego = ZegoConfig{
		AppID:        primaryAppID,
		ServerSecret: secret,
		Secrets:      secrets,
		Configured:   primaryAppID > 0 && isValidSecret,
	}

	if Zego.Configured {
		log.Printf("ZegoCloud configured successfully (AppID: %d, rotationKeys: %d)\n", Zego.AppID, len(secrets))
	} else {
		log.Println("Warning: ZegoCloud ServerSecret must be 32 characters")
	}
}
