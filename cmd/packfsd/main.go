package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	g "github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:7881", "HTTP address")
	dir := flag.String("data", "./data", "private storage directory")
	provider := flag.String("store", "disk", "disk, s3 or bos")
	reuseChunks := flag.Bool("reuse-chunks", false, "Share verified disk chunks across files within an upload")
	chunkCloud := flag.Bool("chunk-cloud", false, "Use rolling chunk recipes for large cloud blobs")
	groupPages := flag.Bool("group-pages", true, "Compress and group metadata pages and split repeatedly edited ranges")
	trusted := flag.Bool("trust-client-sha256", false, "Allow provider CRC32 and writer-supplied SHA-256 on trusted multipart uploads")
	keep := flag.Int("keep", 512, "revisions per root")
	compact := flag.String("compact", "", "Merge sparse pages and repack fragmented ZIPs for a root")
	refs := flag.String("archive-refs", "", "List archives referenced by retained working revisions")
	check := flag.String("check", "", "Check metadata and retained objects for a root without writing")
	recoverRoot := flag.String("restore-head", "", "Restore a missing root head from trusted head JSON on stdin")
	gc := flag.String("gc", "", "collect one root and exit")
	flag.Parse()
	if *check != "" || *recoverRoot != "" {
		if *check != "" && *recoverRoot != "" || *gc != "" || *refs != "" || *compact != "" || !g.Valid(*check+*recoverRoot) || flag.NArg() != 0 {
			log.Fatal("select one maintenance operation and a valid root")
		}
	}
	token := os.Getenv("PACKFS_TOKEN")
	if len(token) < 16 || *keep < 1 || *keep > 4096 {
		log.Fatal("set PACKFS_TOKEN (16+ bytes) and keep 1 to 4096 revisions")
	}
	var db store.Store
	ctx := context.Background()
	if *provider == "disk" {
		db = store.Disk(*dir)
	} else {
		bucket, region, endpoint := os.Getenv("PACKFS_BUCKET"), os.Getenv("PACKFS_REGION"), os.Getenv("PACKFS_ENDPOINT")
		key, secret := os.Getenv("PACKFS_ACCESS_KEY"), os.Getenv("PACKFS_SECRET_KEY")
		if bucket == "" {
			log.Fatal("missing object store bucket")
		}
		switch *provider {
		case "s3":
			sessionToken := os.Getenv("PACKFS_SESSION_TOKEN")
			if sessionToken == "" {
				sessionToken = os.Getenv("AWS_SESSION_TOKEN")
			}
			s3Store, e := store.NewS3WithOptions(ctx, store.S3Options{
				Bucket:       bucket,
				Region:       region,
				Endpoint:     endpoint,
				AccessKey:    key,
				SecretKey:    secret,
				SessionToken: sessionToken,
				SSE:          os.Getenv("PACKFS_S3_SSE"),
				KMSKeyID:     os.Getenv("PACKFS_S3_KMS_KEY"),
				Checksum:     os.Getenv("PACKFS_S3_CHECKSUM"),
			})
			if e != nil {
				log.Fatalf("invalid S3 settings: %v", e)
			}
			db = s3Store
		case "bos":
			if key == "" || secret == "" {
				log.Fatal("missing BOS credentials")
			}
			b, e := store.NewBOS(bucket, endpoint, key, secret)
			if e != nil {
				log.Fatal("invalid BOS settings")
			}
			db = b
		default:
			log.Fatal("unknown store")
		}
		if *check == "" {
			if e := store.Probe(ctx, db, "grovefs/v1/probe/"+tree.ID()); e != nil {
				log.Fatal("conditional storage probe failed")
			}
		}
	}
	s := server.Server{PlainPages: !*groupPages, ReuseChunks: *reuseChunks, ChunkCloud: *chunkCloud, TrustClientSHA256: *trusted, DB: db, Token: token, Prefix: "grovefs/v1", Keep: *keep, Cache: tree.NewCache(64 << 20)}
	if *check != "" {
		if err := s.Tree(*check).Check(ctx); err != nil {
			log.Fatal(err)
		}
		fmt.Println("Verified metadata and retained object references")
		return
	}
	if *recoverRoot != "" {
		const maxHead = 16 << 20
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, maxHead+1))
		if err != nil || len(raw) > maxHead {
			log.Fatal("cannot read saved head JSON up to 16 MiB")
		}
		if err = s.Tree(*recoverRoot).RestoreHead(ctx, raw); err != nil {
			log.Fatal(err)
		}
		fmt.Println("Restored missing head. Run -check before resuming writes.")
		return
	}
	if *refs != "" {
		if !g.Valid(*refs) {
			log.Fatal("invalid root")
		}
		ids, e := s.Tree(*refs).ArchiveDependencies(ctx)
		if e != nil {
			log.Fatal(e)
		}
		for _, id := range ids {
			fmt.Println(id)
		}
		return
	}
	if *compact != "" {
		if !g.Valid(*compact) {
			log.Fatal("invalid root")
		}
		result, e := s.Tree(*compact).Compact(ctx, 256<<20)
		if e != nil {
			log.Fatal(e)
		}
		log.Printf("maintenance: %+v", result)
		if *gc == "" {
			return
		}
	}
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
