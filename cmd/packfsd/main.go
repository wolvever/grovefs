package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/server"
)

const cacheLimit = 64 << 20

func main() {
	addr := flag.String("listen", "127.0.0.1:7881", "HTTP address")
	prefix := flag.String("prefix", "packfs/v1", "Storage namespace under the disk directory or bucket")
	dir := flag.String("data", "./data", "private storage directory")
	provider := flag.String("store", "disk", "disk, s3 or bos")
	reuseChunks := flag.Bool("reuse-chunks", false, "Share verified disk chunks across files within an upload")
	chunkCloud := flag.Bool("chunk-cloud", false, "Use rolling chunk recipes for large cloud blobs")
	groupPages := flag.Bool("group-pages", true, "Compress and group metadata pages and split repeatedly edited ranges")
	trusted := flag.Bool("trust-client-sha256", false, "Allow provider CRC32 and writer-supplied SHA-256 on trusted multipart uploads")
	keep := flag.Int("keep", 512, "revisions per root")
	sources := flag.String("source-zips", "", "Reloadable JSON file of trusted source ZIPs and directories for selected roots")
	sourceBucket := flag.String("source-bucket", "", "Separate source bucket on the same provider. Writes require an explicit snapshot or hybrid mapping")
	var op maintenance
	op.register(flag.CommandLine)
	flag.Parse()
	if !tree.ValidPrefix(*prefix) {
		log.Fatal("use a relative -prefix without dot or empty components")
	}
	if err := op.validate(flag.NArg()); err != nil {
		log.Fatal(err)
	}
	token := os.Getenv("PACKFS_TOKEN")
	if len(token) < 16 || *keep < 1 || *keep > 4096 {
		log.Fatal("set PACKFS_TOKEN (16+ bytes) and keep 1 to 4096 revisions")
	}
	cfg := sourceFile{path: *sources, prefix: *prefix, bucket: *sourceBucket}
	if cfg.bucket == "" && *provider != "disk" {
		cfg.bucket = os.Getenv("PACKFS_BUCKET")
	}
	var targets map[string]*tree.SnapshotTarget
	var bindings map[string]map[string]string
	if *sources != "" {
		v, err := cfg.load()
		if err != nil {
			log.Fatal(err)
		}
		bindings, targets = v.roots, v.targets
	} else if *sourceBucket != "" || op.link != "" || op.replay != "" || op.snapshot != "" || op.check != "" && op.revision != "" {
		log.Fatal("specify -source-zips")
	}
	var db, source store.Store
	ctx := context.Background()
	if *provider == "disk" {
		if *sourceBucket != "" {
			log.Fatal("-source-bucket requires cloud storage")
		}
		db = store.Disk(*dir)
	} else {
		bucket, region, endpoint := os.Getenv("PACKFS_BUCKET"), os.Getenv("PACKFS_REGION"), os.Getenv("PACKFS_ENDPOINT")
		key, secret := os.Getenv("PACKFS_ACCESS_KEY"), os.Getenv("PACKFS_SECRET_KEY")
		if bucket == "" {
			log.Fatal("missing object store bucket")
		}
		connect := func(bucket string) store.Store {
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
				return s3Store
			case "bos":
				if key == "" || secret == "" {
					log.Fatal("missing BOS credentials")
				}
				b, e := store.NewBOS(bucket, endpoint, key, secret)
				if e != nil {
					log.Fatal("invalid BOS settings")
				}
				return b
			default:
				log.Fatal("unknown store")
				return nil
			}
		}
		db = connect(bucket)
		if *sourceBucket != "" && !op.releasesOnly {
			source = connect(*sourceBucket)
		}
		if !op.readOnly() && op.snapshot == "" {
			if e := store.Probe(ctx, db, *prefix+"/probe/"+tree.ID()); e != nil {
				log.Fatal("conditional storage probe failed")
			}
		}
	}
	if bindings != nil && source == nil {
		source = db
	}
	s := server.Server{SnapshotTargets: targets, SourceDB: source, SourceZIPs: bindings, PlainPages: !*groupPages, ReuseChunks: *reuseChunks, ChunkCloud: *chunkCloud, TrustClientSHA256: *trusted, DB: db, Token: token, Prefix: *prefix, Keep: *keep, Cache: tree.NewCache(cacheLimit)}
	if op != (maintenance{}) {
		if err := op.run(ctx, s, os.Stdin, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	h := http.Server{Addr: *addr, Handler: s, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 15 * time.Minute, WriteTimeout: 30 * time.Minute, IdleTimeout: 90 * time.Second}
	if *sources != "" {
		h.Handler = cfg.handler(s)
	}
	log.Fatal(h.ListenAndServe())
}
