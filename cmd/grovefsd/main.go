package main

import (
	"context"
	"flag"
	"github.com/wolvever/grovefs/internal/store"
	"github.com/wolvever/grovefs/internal/tree"
	g "github.com/wolvever/grovefs/sdk"
	"github.com/wolvever/grovefs/server"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:7881", "HTTP address")
	dir := flag.String("data", "./data", "private storage directory")
	provider := flag.String("store", "disk", "disk, s3 or bos")
	keep := flag.Int("keep", 512, "revisions per root")
	gc := flag.String("gc", "", "collect one root and exit")
	flag.Parse()
	token := os.Getenv("GROVEFS_TOKEN")
	if len(token) < 16 || *keep < 1 || *keep > 4096 {
		log.Fatal("set GROVEFS_TOKEN (16+ bytes) and keep 1 to 4096 revisions")
	}
	var db store.Store
	ctx := context.Background()
	if *provider == "disk" {
		db = store.Disk(*dir)
	} else {
		bucket, region, endpoint := os.Getenv("GROVEFS_BUCKET"), os.Getenv("GROVEFS_REGION"), os.Getenv("GROVEFS_ENDPOINT")
		key, secret := os.Getenv("GROVEFS_ACCESS_KEY"), os.Getenv("GROVEFS_SECRET_KEY")
		if key == "" || secret == "" || bucket == "" {
			log.Fatal("missing object store settings")
		}
		switch *provider {
		case "s3":
			db = store.NewS3(bucket, region, endpoint, key, secret)
		case "bos":
			b, e := store.NewBOS(bucket, endpoint, key, secret)
			if e != nil {
				log.Fatal("invalid BOS settings")
			}
			db = b
		default:
			log.Fatal("unknown store")
		}
		if e := store.Probe(ctx, db, "grovefs/v1/probe/"+tree.ID()); e != nil {
			log.Fatal("conditional storage probe failed")
		}
	}
	s := server.Server{DB: db, Token: token, Prefix: "grovefs/v1", Keep: *keep}
	if *gc != "" {
		if !g.Valid(*gc) {
			log.Fatal("invalid root")
		}
		n, e := s.Tree(*gc).Collect(ctx, time.Now())
		if e != nil {
			log.Fatal(e)
		}
		log.Printf("removed %d objects", n)
		return
	}
	h := http.Server{Addr: *addr, Handler: s, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 15 * time.Minute, WriteTimeout: 30 * time.Minute, IdleTimeout: 90 * time.Second}
	log.Fatal(h.ListenAndServe())
}
