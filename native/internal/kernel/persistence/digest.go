package persistence

import (
	"context"
	"os"
)

func digestFile(rt *os.Root, rel string) (FileDigest, error) {
	return digest(context.Background(), rt, rel)
}
