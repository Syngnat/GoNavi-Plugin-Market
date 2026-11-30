package market

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type httpFixture struct {
	repo    *memoryRepo
	server  *Server
	handler http.Handler
	tokens  map[string]string
}

func newHTTPFixture(t *testing.T) *httpFixture {
	t.Helper()
	repo := newMemoryRepo()
	tokens := map[string]string{"publisher": strings.Repeat("p", 43), "admin": strings.Repeat("a", 43), "user": strings.Repeat("u", 43)}
	for _, a := range []Account{{ID: "1", Login: "author", Role: "publisher", PublisherID: "acme"}, {ID: "2", Login: "reviewer", Role: "admin"}, {ID: "3", Login: "reader", Role: "user"}} {
		repo.accounts[a.ID] = a
		repo.sessions[secretHash(tokens[a.Role])] = testSession{accountID: a.ID, expires: time.Now().Add(time.Hour)}
	}
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(ServerOptions{Repository: repo, Artifacts: store, PublicURL: "http://localhost:8090"})
	if err != nil {
		t.Fatal(err)
	}
	return &httpFixture{repo: repo, server: server, handler: server.Handler(), tokens: tokens}
}

// newSyncFixture wires a stub release fetcher into the fixture server.
func newSyncFixture(t *testing.T, releases ReleaseFetcher) *httpFixture {
	t.Helper()
	f := newHTTPFixture(t)
	if err := f.server.setReleaseFetcher(releases); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *httpFixture) request(method, path, role string, body io.Reader) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "http://localhost:8090/api/v1"+path, body)
	if role != "" {
		request.Header.Set("Authorization", "Bearer "+f.tokens[role])
	}
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func (f *httpFixture) anonymousRequest(method, path, installationID string, body io.Reader) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "http://localhost:8090/api/v1"+path, body)
	if installationID != "" {
		request.Header.Set(anonymousInstallationHeader, installationID)
	}
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func assertStatus(t *testing.T, r *httptest.ResponseRecorder, status int) {
	t.Helper()
	if r.Code != status {
		t.Fatalf("status=%d want=%d body=%s", r.Code, status, r.Body.String())
	}
}

func decodeResponse[T any](t *testing.T, r *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(r.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode response: %v; %s", err, r.Body.String())
	}
	return value
}

func archiveFixture(t *testing.T, id, version, minHost string) []byte {
	t.Helper()
	manifest := map[string]any{"schemaVersion": 1, "apiVersion": 1, "id": id, "name": "Example", "version": version, "permissions": []string{},
		"author": "Untrusted display label", "backend": map[string]any{"default": map[string]any{"executable": "bin/plugin", "runtime": "native"}}}
	if minHost != "" {
		manifest["minHostVersion"] = minHost
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	writer := zip.NewWriter(&body)
	for _, file := range []struct {
		name string
		data []byte
	}{{name: "gonavi.plugin.json", data: encoded}, {name: "bin/plugin", data: []byte("not executed")}} {
		entry, createErr := writer.Create(file.name)
		if createErr != nil {
			t.Fatal(createErr)
		}
		if _, err = entry.Write(file.data); err != nil {
			t.Fatal(err)
		}
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func (f *httpFixture) upload(t *testing.T, id, version, role string, archive []byte, extra map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	fields := map[string]string{"pluginId": id, "version": version}
	for key, value := range extra {
		fields[key] = value
	}
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatal(err)
		}
	}
	part, err := writer.CreateFormFile("package", "plugin.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write(archive); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://localhost:8090/api/v1/submissions", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+f.tokens[role])
	result := httptest.NewRecorder()
	f.handler.ServeHTTP(result, req)
	return result
}

func (f *httpFixture) publish(t *testing.T, id, version, minHost string) Submission {
	t.Helper()
	response := f.upload(t, id, version, "publisher", archiveFixture(t, id, version, minHost), nil)
	assertStatus(t, response, 201)
	submission := decodeResponse[Submission](t, response)
	if submission.State != "published" {
		t.Fatalf("state=%s", submission.State)
	}
	return submission
}

func TestHTTPSelfPublicationAndImmutableDownload(t *testing.T) {
	f := newHTTPFixture(t)
	payload := archiveFixture(t, "acme.example", "1.0.0", "")
	response := f.upload(t, "acme.example", "1.0.0", "publisher", payload, nil)
	assertStatus(t, response, 201)
	submission := decodeResponse[Submission](t, response)
	page := decodeResponse[CatalogPage](t, f.request("GET", "/plugins", "", nil))
	if len(page.Items) != 1 || page.Items[0].Version != "1.0.0" {
		t.Fatal("self-published version is not visible")
	}
	detail := decodeResponse[MarketPlugin](t, f.request("GET", "/plugins/acme.example", "", nil))
	hash := sha256.Sum256(payload)
	if detail.Official || detail.Artifact.SHA256 != hex.EncodeToString(hash[:]) || len(detail.Manifest) == 0 {
		t.Fatalf("invalid public detail: %+v", detail)
	}
	if detail.Artifact.URL != "http://localhost:8090/api/v1/artifacts/"+submission.SHA256 {
		t.Fatal("artifact changed origin")
	}
	download := f.request("GET", "/artifacts/"+submission.SHA256, "", nil)
	assertStatus(t, download, 200)
	if !bytes.Equal(download.Body.Bytes(), payload) {
		t.Fatal("artifact changed")
	}
	assertStatus(t, f.upload(t, "acme.example", "1.0.0", "publisher", payload, nil), 409)
	assertStatus(t, f.request("POST", "/admin/submissions/"+submission.ID+"/yank", "admin", strings.NewReader(`{"reason":"security issue"}`)), 200)
	for _, path := range []string{"/plugins/acme.example", "/plugins/acme.example/versions", "/artifacts/" + submission.SHA256} {
		assertStatus(t, f.request("GET", path, "", nil), 404)
	}
	audit := decodeResponse[[]Audit](t, f.request("GET", "/admin/audit", "admin", nil))
	if len(audit) < 6 {
		t.Fatal("missing publication history")
	}
}

func TestHTTPRatingsCreateReplyEditDeleteAndModeration(t *testing.T) {
	f := newHTTPFixture(t)
	f.publish(t, "acme.example", "1.0.0", "")
	ratingPath := "/plugins/acme.example/ratings"
	assertStatus(t, f.request("POST", ratingPath, "", strings.NewReader(`{"stars":5}`)), 401)
	assertStatus(t, f.request("POST", ratingPath, "publisher", strings.NewReader(`{"stars":5}`)), 403)

	first := decodeResponse[Rating](t, f.request("POST", ratingPath, "user", strings.NewReader(`{"stars":5,"body":"first","version":"1.0.0"}`)))
	second := decodeResponse[Rating](t, f.request("POST", ratingPath, "user", strings.NewReader(`{"stars":2,"body":"second","version":"1.0.0"}`)))
	if first.ID == 0 || second.ID == first.ID {
		t.Fatalf("multiple reviews were not created: %+v %+v", first, second)
	}
	if first.UserName != "reader" || second.UserName != "reader" {
		t.Fatalf("review user names=%q/%q", first.UserName, second.UserName)
	}
	detail := decodeResponse[MarketPlugin](t, f.request("GET", "/plugins/acme.example", "", nil))
	if detail.RatingCount != 2 || detail.RatingAverage != 3.5 {
		t.Fatalf("aggregate=%+v", detail)
	}

	reply := decodeResponse[Rating](t, f.request("POST", ratingPath+"/"+strconv.FormatInt(first.ID, 10)+"/replies", "user", strings.NewReader(`{"body":"thanks"}`)))
	if reply.ParentID == nil || *reply.ParentID != first.ID || reply.Stars != 0 || reply.UserName != "reader" {
		t.Fatalf("reply=%+v", reply)
	}
	ratings := decodeResponse[[]Rating](t, f.request("GET", ratingPath, "", nil))
	foundReply := false
	for _, rating := range ratings {
		if rating.ID == first.ID && len(rating.Replies) == 1 && rating.Replies[0].Body == "thanks" {
			if rating.UserName != "reader" || rating.Replies[0].UserName != "reader" {
				t.Fatalf("review user names=%q/%q", rating.UserName, rating.Replies[0].UserName)
			}
			foundReply = true
		}
	}
	if !foundReply {
		t.Fatal("reply not nested in review list")
	}

	assertStatus(t, f.request("PUT", ratingPath+"/"+strconv.FormatInt(first.ID, 10), "user", strings.NewReader(`{"stars":1,"body":"edited"}`)), 200)
	assertStatus(t, f.request("DELETE", ratingPath+"/"+strconv.FormatInt(first.ID, 10)+"/replies/"+strconv.FormatInt(reply.ID, 10), "user", nil), 200)
	assertStatus(t, f.request("DELETE", ratingPath+"/"+strconv.FormatInt(second.ID, 10), "user", nil), 200)
	ratings = decodeResponse[[]Rating](t, f.request("GET", ratingPath, "", nil))
	if len(ratings) != 1 || len(ratings[0].Replies) != 0 {
		t.Fatalf("ratings after delete=%+v", ratings)
	}

	assertStatus(t, f.request("POST", "/admin/plugins/acme.example/ratings/3/hide", "admin", strings.NewReader(`{"reason":"abuse"}`)), 200)
	assertStatus(t, f.request("POST", ratingPath, "user", strings.NewReader(`{"stars":5,"body":"after hide"}`)), 200)
	detail = decodeResponse[MarketPlugin](t, f.request("GET", "/plugins/acme.example", "", nil))
	if detail.RatingCount != 0 {
		t.Fatal("hidden or recreated rating counted")
	}
}

func TestHTTPConcurrentRatingsAllowMultiple(t *testing.T) {
	f := newHTTPFixture(t)
	f.publish(t, "acme.example", "1.0.0", "")
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := f.request("POST", "/plugins/acme.example/ratings", "user", strings.NewReader(`{"stars":4}`))
			if r.Code != 200 {
				t.Errorf("concurrent status=%d", r.Code)
			}
		}()
	}
	wg.Wait()
	item, err := f.repo.Plugin(context.Background(), "acme.example")
	if err != nil || item.RatingCount != 24 || item.RatingAverage != 4 {
		t.Fatalf("aggregate=%+v err=%v", item, err)
	}
}

func TestHTTPAnonymousRatingUpsertsOneReviewPerInstallation(t *testing.T) {
	f := newHTTPFixture(t)
	f.publish(t, "acme.example", "1.0.0", "")
	path := "/plugins/acme.example/rating/anonymous"
	assertStatus(t, f.anonymousRequest("PUT", path, "", strings.NewReader(`{"stars":5}`)), 400)
	assertStatus(t, f.anonymousRequest("PUT", path, strings.Repeat("g", 43), strings.NewReader(`{"stars":0}`)), 400)

	first := decodeResponse[Rating](t, f.anonymousRequest("PUT", path, strings.Repeat("g", 43), strings.NewReader(`{"stars":5,"body":"first","version":"1.0.0"}`)))
	if first.ID == 0 || !first.Anonymous || first.UserName != "" || first.UserID == "" {
		t.Fatalf("anonymous rating=%+v", first)
	}
	second := decodeResponse[Rating](t, f.anonymousRequest("PUT", path, strings.Repeat("g", 43), strings.NewReader(`{"stars":2,"body":"updated","version":"1.0.0"}`)))
	if second.ID != first.ID || second.Stars != 2 || second.Body != "updated" {
		t.Fatalf("anonymous upsert=%+v first=%+v", second, first)
	}
	other := decodeResponse[Rating](t, f.anonymousRequest("PUT", path, strings.Repeat("h", 43), strings.NewReader(`{"stars":4,"body":"other"}`)))
	if other.ID == first.ID || other.UserID == first.UserID {
		t.Fatalf("different installations shared identity: %+v %+v", other, first)
	}
	detail := decodeResponse[MarketPlugin](t, f.request("GET", "/plugins/acme.example", "", nil))
	if detail.RatingCount != 2 || detail.RatingAverage != 3 {
		t.Fatalf("aggregate=%+v", detail)
	}
	ratings := decodeResponse[[]Rating](t, f.request("GET", "/plugins/acme.example/ratings", "", nil))
	if len(ratings) != 2 {
		t.Fatalf("ratings=%+v", ratings)
	}
	for _, rating := range ratings {
		if !rating.Anonymous || rating.UserName != "" {
			t.Fatalf("public anonymous rating leaked identity: %+v", rating)
		}
	}
}
