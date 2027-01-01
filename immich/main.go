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
	v := &viewServer{}
	if discover {
		v, err = newView(context.Background(), c, cfg, nil)
		if err != nil {
			log.Fatal(err)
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
		if os.Args[1] == "serve" {
			control := http.Server{Addr: adminListen, Handler: v.uploads.adminHandler(token), ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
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
		items, e := c.List(ctx)
		if e != nil {
			log.Fatal(e)
		}
		pictures, videos, cached := 0, 0, 0
		for i, a := range items {
			if a.Kind == "VIDEO" {
				videos++
			} else {
				pictures++
			}
			if i < 10 {
				if _, e := c.Thumbnail(ctx, a); e == nil {
					cached++
				}
			}
		}
		fmt.Printf("photos=%d videos=%d cached=%d/%d\n", pictures, videos, cached, min(len(items), 10))
		return
	}
	srv := http.Server{Addr: "127.0.0.1:8339", Handler: v, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32768}
	log.Fatal(srv.ListenAndServe())
}
