package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	if len(os.Args) < 2 || (os.Args[1] != "check" && os.Args[1] != "serve") {
		log.Fatal("expected check or serve (use check -h or serve -h for flags)")
	}
	flags := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	root := flags.String("root", "", "Indexed library")
	db := flags.String("db", "", "Filestash catalog.sqlite")
	thumbs := flags.String("thumbnails", "", "Filestash thumbnails-v1")
	stage := flags.String("upload-stage", "", "Private temporary folder on library volume")
	state := flags.String("upload-state", "", "Private service data directory for upload receipts")
	photoFile := flags.String("photo-search-token-file", "", "optional dedicated loopback ranking token, enables shared photo features")
	indexPort := flags.Int("indexer-port", 8335, "local indexer port for photo search")
	adminToken := flags.String("admin-token", "", "Local Filestash control credential file")
	var cfg viewConfig
	flags.StringVar(&cfg.externalURL, "external-url", "", "HTTPS origin (required for serve) of the mobile API")
	flags.Func("alias", "Additional HTTPS origin (repeatable)", func(value string) error {
		cfg.aliases = append(cfg.aliases, value)
		return nil
	})
	flags.StringVar(&cfg.issuer, "oidc-issuer", "", "Exact HTTPS issuer URL for OIDC discovery (required for serve)")
	flags.StringVar(&cfg.clientID, "oidc-client-id", "immich-view", "Public OIDC client ID")
	flags.Parse(os.Args[2:])
	discover := os.Args[1] == "serve"
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "external-url", "alias", "oidc-issuer", "oidc-client-id":
			discover = true
		}
	})
	if flags.NArg() != 0 || *root == "" || *db == "" || *thumbs == "" {
		log.Fatal("expected --root, --db and --thumbnails")
	}
	c, err := openCatalog(*db, *root, *thumbs)
	if err != nil {
		log.Fatalf("catalog open: %v", err)
	}
	defer c.Close()
	v := &viewServer{db: c}
	if discover {
		v, err = newView(context.Background(), c, cfg, nil)
		if err != nil {
			log.Fatal(err)
		}
	}
	if *photoFile != "" {
		v.photos, err = newRankingClient(c.(*catalogReader), *photoFile, *indexPort)
		if err != nil {
			log.Fatal("invalid photo search configuration")
		}
		if _, err = v.photos.enabled(context.Background()); err != nil {
			log.Fatal("shared photo index unavailable")
		}
	}
	if *stage != "" || *state != "" {
		v.uploads, err = openUploads(c.(*catalogReader), *stage, *state)
		if err != nil {
			log.Fatalf("upload configuration: %v", err)
		}
		defer v.uploads.Close()
	}
	if *adminToken != "" {
		if v.uploads == nil {
			log.Fatal("admin control requires the upload store")
		}
		token, err := readAdminToken(*adminToken)
		if err != nil {
			log.Fatal("admin credential unavailable")
		}
		if v.photos != nil && token == v.photos.key {
			log.Fatal("use a separate photo search token")
		}
		if os.Args[1] == "serve" {
			control := http.Server{Addr: adminListen, Handler: v.adminHandler(token), ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
			go func() { log.Fatal(control.ListenAndServe()) }()
		}
	}
	if os.Args[1] == "check" {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if v.uploads != nil {
			if e := v.uploads.inScope(ctx); e != nil {
				log.Fatal(e)
			}
		}
		snapshot, e := v.snapshot(ctx, "")
		if e != nil {
			log.Fatal(e)
		}
		pictures, videos, cached, live := 0, 0, 0, 0
		for _, a := range snapshot.items {
			if a.Upload.Hidden {
				continue
			}
			if a.Upload.LiveID != "" {
				live++
			}
			if a.Kind == "VIDEO" {
				videos++
			} else {
				pictures++
			}
			if pictures+videos <= 10 {
				if _, e := c.Thumbnail(ctx, a); e == nil {
					cached++
				}
			}
		}
		fmt.Printf("photos=%d videos=%d cached=%d/%d livePhotos=%d\n", pictures, videos, cached, min(pictures+videos, 10), live)
		return
	}
	srv := http.Server{Addr: "127.0.0.1:8339", Handler: v, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32768}
	log.Fatal(srv.ListenAndServe())
}
