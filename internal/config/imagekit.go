package config

import (
	"log"
	"os"
)

type ImageKitConfig struct {
	PublicKey   string
	PrivateKey  string
	URLEndpoint string
	Configured  bool
}

var ImageKit ImageKitConfig

func InitImageKit() {
	pub := os.Getenv("IMAGEKIT_PUBLIC_KEY")
	priv := os.Getenv("IMAGEKIT_PRIVATE_KEY")
	url := os.Getenv("IMAGEKIT_URL_ENDPOINT")

	configured := pub != "" && priv != "" && url != ""

	ImageKit = ImageKitConfig{
		PublicKey:   pub,
		PrivateKey:  priv,
		URLEndpoint: url,
		Configured:  configured,
	}

	if configured {
		log.Println("ImageKit configured successfully")
	} else {
		log.Println("Warning: ImageKit credentials missing in env")
	}
}
