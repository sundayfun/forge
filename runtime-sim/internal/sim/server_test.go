package sim

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChatCompletion(t *testing.T) {
	server := httptest.NewServer((&Runtime{Mode: "llm", Model: "test/model"}).Handler())
	defer server.Close()
	response, err := http.Post(server.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
}

func TestArtifactStore(t *testing.T) {
	store := &ArtifactStore{Root: t.TempDir()}
	server := httptest.NewServer(store.Handler())
	defer server.Close()
	request, _ := http.NewRequest(http.MethodPut, server.URL+"/artifacts/demo/run", strings.NewReader(`{"ok":true}`))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("put status = %d", response.StatusCode)
	}
	response, err = http.Get(server.URL + "/artifacts/demo/run")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("get status = %d", response.StatusCode)
	}
}
