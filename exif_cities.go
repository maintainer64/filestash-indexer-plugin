package main

import (
	"archive/zip"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// GeoNames cities1000, https://www.geonames.org/, CC BY 4.0. This is a
// nearest populated place and its ISO code, not a border or address lookup.
const citiesName = "cities1000.txt"
const cityMaxBytes = 96 << 20
const cityMaxZip = 32 << 20
const nearbyKm = 75
const cityCellWidth = nearbyKm / 6371.0

type cityRecord struct {
	xyz                    [3]float64
	name, country, aliases string
}
type cityGrid map[[3]int][]cityRecord
type exifCities struct {
	mu      sync.Mutex
	loaded  bool
	grid    cityGrid
	filling sync.Mutex
}

func cityPoint(lat, lon float64) ([3]float64, [3]int) {
	z, r := math.Sincos(lat * math.Pi / 180)
	y, x := math.Sincos(lon * math.Pi / 180)
	xyz := [3]float64{x * r, y * r, z}
	var cell [3]int
	for i, v := range xyz {
		cell[i] = int(math.Floor(v / cityCellWidth))
	}
	return xyz, cell
}

// Grid in 3D avoids special cases at longitude ±180 and near the poles.
func (g cityGrid) nearest(lat, lon float64) cityRecord {
	if len(g) == 0 {
		return cityRecord{}
	}
	p, k := cityPoint(lat, lon)
	maxChord := 2 * math.Sin(cityCellWidth/2)
	best := maxChord * maxChord
	var result cityRecord
	for i := k[0] - 1; i <= k[0]+1; i++ {
		for j := k[1] - 1; j <= k[1]+1; j++ {
			for z := k[2] - 1; z <= k[2]+1; z++ {
				for _, c := range g[[3]int{i, j, z}] {
					dx, dy, dz := p[0]-c.xyz[0], p[1]-c.xyz[1], p[2]-c.xyz[2]
					if d := dx*dx + dy*dy + dz*dz; d < best {
						best = d
						result = c
					}
				}
			}
		}
	}
	return result
}

func cityAliases(primary, ascii, other string) string {
	aliases := ""
	if ascii != primary && len(ascii) <= 256 && exifText(ascii) {
		aliases = ascii
	}
	for part := range strings.SplitSeq(other, ",") {
		if part == primary || len(part) > 256 || !strings.ContainsFunc(part, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) }) || !exifText(part) {
			continue
		}
		if len(aliases)+len(part) >= 1024 {
			break
		}
		aliases += " " + part
	}
	return strings.TrimSpace(aliases)
}

var badCities = errors.New("invalid GeoNames cities1000 data")

func readCities(ctx context.Context, r io.Reader) (cityGrid, error) {
	g := cityGrid{}
	// GeoNames sometimes returns a district (PPLX), e.g. Sultanahmet.
	// Preserve that nearest label and include a close-by administrative
	// centre in the search aliases only, never in another region/country.
	type district struct {
		cell   [3]int
		index  int
		region string
	}
	var districts []district
	centres := map[string]cityRecord{}
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 64<<10), 256<<10)
	n := 0
	for scan.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := scan.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.SplitN(line, "\t", 12)
		n++
		if n > 300000 || len(f) < 10 || len(f[1]) == 0 || len(f[1]) > 800 || !exifText(f[1]) || len(f[8]) != 2 || strings.Trim(f[8], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			return nil, badCities
		}
		lat, err1 := strconv.ParseFloat(f[4], 64)
		lon, err2 := strconv.ParseFloat(f[5], 64)
		if err1 != nil || err2 != nil || !(math.Abs(lat) <= 90 && math.Abs(lon) <= 180) {
			return nil, badCities
		}
		xyz, key := cityPoint(lat, lon)
		place := cityRecord{xyz, strings.Clone(f[1]), strings.Clone(f[8]), strings.Clone(cityAliases(f[1], f[2], f[3]))}
		if len(f) >= 11 && f[10] != "" && len(f[10]) <= 20 {
			switch f[7] {
			case "PPLC", "PPLA":
				centres[f[8]+f[10]] = place
			case "PPLX":
				districts = append(districts, district{key, len(g[key]), f[8] + f[10]})
			}
		}
		g[key] = append(g[key], place)
	}
	if scan.Err() != nil || n == 0 {
		return nil, badCities
	}
	for _, d := range districts {
		if centre, ok := centres[d.region]; ok {
			place := &g[d.cell][d.index]
			distance := 0.0
			for i, v := range place.xyz {
				diff := v - centre.xyz[i]
				distance += diff * diff
			}
			const max = 30.0 / 6371
			if distance < max*max {
				place.aliases = strings.TrimSpace(place.aliases + " " + centre.name + " " + centre.aliases)
			}
		}
	}
	return g, nil
}

func (c *catalog) clearCities() {
	c.geo.mu.Lock()
	c.geo.grid = nil
	c.geo.loaded = false
	c.geo.mu.Unlock()
}

func (c *catalog) exifGrid(ctx context.Context, refresh bool) cityGrid {
	if c.smartDir == "" {
		return nil
	}
	c.geo.mu.Lock()
	defer c.geo.mu.Unlock()
	if s := c.smartSettings(); !s.EXIF || !s.Places {
		return nil
	}
	if !c.geo.loaded || refresh && c.geo.grid == nil {
		c.geo.grid, _ = localCities(ctx, c.smartDir)
		c.geo.loaded = ctx.Err() == nil
	}
	return c.geo.grid
}

func localCities(ctx context.Context, dir string) (cityGrid, error) {
	if !filepath.IsAbs(dir) {
		return nil, badCities
	}
	ds, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !ds.IsDir() || isLink(ds) {
		return nil, badCities
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	st, err := root.Lstat(citiesName)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || isLink(st) || st.Size() > cityMaxBytes {
		return nil, badCities
	}
	f, err := root.Open(citiesName)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readCities(ctx, io.LimitReader(f, cityMaxBytes))
}

// Only the explicit install action may connect to GeoNames. Never send
// coordinates or filenames. A provisioned, valid offline dump is enough.
func installCities(ctx context.Context, dir string) error {
	if _, err := localCities(ctx, dir); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	client := &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	z, err := os.CreateTemp(dir, ".geonames-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(z.Name())
	defer z.Close()
	n, err := fetchCities(ctx, client, z)
	if err != nil {
		return err
	}
	return unpackCities(ctx, dir, z, n)
}

const citiesURL = "https://download.geonames.org/export/dump/cities1000.zip"

func fetchCities(ctx context.Context, client *http.Client, z *os.File) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, citiesURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	size := resp.ContentLength
	if resp.StatusCode != http.StatusOK || size > cityMaxZip {
		return 0, badCities
	}
	n, err := io.Copy(z, io.LimitReader(resp.Body, cityMaxZip+1))
	if err == nil && n <= cityMaxZip && (size < 0 || n == size) {
		return n, nil
	}
	// Some connections consistently stop after the first TLS record.
	// Only continue a known representation with a strong validator.
	tag := resp.Header.Get("ETag")
	const part int64 = 16 << 10
	if n <= 0 || n >= size || size-n > 1024*part || len(tag) < 3 || tag[0] != '"' || tag[len(tag)-1] != '"' || resp.Header.Get("Accept-Ranges") != "bytes" {
		return 0, badCities
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	const lanes = 4
	var wg sync.WaitGroup
	for lane := range lanes {
		wg.Go(func() {
			for off := n + int64(lane)*part; off < size && ctx.Err() == nil; off += part * lanes {
				end := min(size, off+part) - 1
				data, err := cityRange(ctx, client, tag, off, end, size)
				if err != nil && !errors.Is(err, badCities) && ctx.Err() == nil {
					data, err = cityRange(ctx, client, tag, off, end, size)
				}
				if err == nil {
					_, err = z.WriteAt(data, off)
				}
				if err != nil {
					stop(err)
					return
				}
			}
		})
	}
	wg.Wait()
	return size, context.Cause(ctx)
}

func cityRange(ctx context.Context, client *http.Client, tag string, start, end, size int64) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, citiesURL, nil)
	if err != nil {
		return nil, err
	}
	r.Close = true
	r.Header.Set("Accept-Encoding", "identity")
	r.Header.Set("If-Range", tag)
	r.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := client.Do(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	length := end - start + 1
	if resp.StatusCode != http.StatusPartialContent || resp.ContentLength != length || resp.Header.Get("ETag") != tag ||
		resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", start, end, size) {
		return nil, badCities
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, length+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) != length {
		return nil, io.ErrUnexpectedEOF
	}
	return body, nil
}

func unpackCities(ctx context.Context, dir string, source io.ReaderAt, n int64) error {
	if n <= 0 || n > cityMaxZip {
		return badCities
	}
	z, err := zip.NewReader(source, n)
	if err != nil || len(z.File) != 1 {
		return badCities
	}
	f := z.File[0]
	if f.Name != citiesName || !f.Mode().IsRegular() || f.UncompressedSize64 > cityMaxBytes {
		return badCities
	}
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	tmp, err := os.CreateTemp(dir, ".geonames-*.part")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	written, err := io.Copy(tmp, io.LimitReader(r, cityMaxBytes+1))
	if err != nil || written > cityMaxBytes || uint64(written) != f.UncompressedSize64 {
		return badCities
	}
	if _, err = tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err = readCities(ctx, tmp); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	// Never replace an administrator's own offline file.
	return os.Link(tmp.Name(), filepath.Join(dir, citiesName))
}
