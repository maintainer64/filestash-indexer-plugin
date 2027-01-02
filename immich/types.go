package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"time"
)

type User struct{ ID, Name, Email string }
type Asset struct {
	ID, Path, Name, Kind, Checksum, Stamp string
	Created, Modified                     time.Time
	Size                                  int64
	Upload                                uploadInfo
	indexedVideoID                        string
	durationMS                            int32 // indexer-derived video metadata, zero when unknown
}
type Library interface {
	Version(context.Context) (int64, error)
	List(context.Context) ([]Asset, error)
	Thumbnail(context.Context, Asset) ([]byte, error)
	Original(context.Context, Asset) (*os.File, error)
	Close() error
}

func respond(w http.ResponseWriter, status int, obj any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(obj)
}
