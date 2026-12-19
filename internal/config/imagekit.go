package config

import (
	"log"
	"os"
	"strings"
)

type ImageKitConfig struct {
	PublicKey   string
	PrivateKey  string
	URLEndpoint string
	Configured  bool
}

var ImageKit ImageKitConfig

func cleanImageKitEnv(key string) string {
	val := strings.TrimSpace(os.Getenv(key))
	val = strings.ReplaceAll(val, "\r", "")
	val = strings.ReplaceAll(val, "\n", "")
	val = strings.TrimSpace(val)
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		val = strings.TrimSpace(val[1 : len(val)-1])
	}
	return val
}

func InitImageKit() {
	pub := cleanImageKitEnv("IMAGEKIT_PUBLIC_KEY")
	priv := cleanImageKitEnv("IMAGEKIT_PRIVATE_KEY")
	url := strings.TrimRight(cleanImageKitEnv("IMAGEKIT_URL_ENDPOINT"), "/")

	validPub := strings.HasPrefix(pub, "public_")
	validPriv := strings.HasPrefix(priv, "private_")
	validURL := strings.HasPrefix(url, "https://")
	configured := validPub && validPriv && validURL

	ImageKit = ImageKitConfig{
		PublicKey:   pub,
		PrivateKey:  priv,
		URLEndpoint: url,
		Configured:  configured,
	}

	if configured {
		prefix := pub
		if len(prefix) > 12 {
			prefix = prefix[:12]
		}
		log.Printf("ImageKit configured successfully (publicKeyPrefix: %s..., endpoint: %s)\n", prefix, url)
		return
	}

	log.Printf("Warning: ImageKit config invalid or missing (hasPublicKey=%t, hasPrivateKey=%t, hasHttpsEndpoint=%t)\n", validPub, validPriv, validURL)
}
