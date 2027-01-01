package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSubagentsConversationHandlerValidation(t *testing.T) {
	handler := subagentsConversationHandler(nil)

	post := httptest.NewRequest(http.MethodPost, subagentsConversationPath+"?child_id=subturn-1", nil)
	postRecorder := httptest.NewRecorder()
	handler.ServeHTTP(postRecorder, post)
	if postRecorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want %d", postRecorder.Code, http.StatusMethodNotAllowed)
	}

	missing := httptest.NewRequest(http.MethodGet, subagentsConversationPath, nil)
	missingRecorder := httptest.NewRecorder()
	handler.ServeHTTP(missingRecorder, missing)
	if missingRecorder.Code != http.StatusBadRequest {
		t.Fatalf("GET without child_id status = %d, want %d", missingRecorder.Code, http.StatusBadRequest)
	}

	get := httptest.NewRequest(http.MethodGet, subagentsConversationPath+"?child_id=subturn-1", nil)
	getRecorder := httptest.NewRecorder()
	handler.ServeHTTP(getRecorder, get)
	if getRecorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET status = %d, want %d", getRecorder.Code, http.StatusServiceUnavailable)
	}
}

func TestBuildSubagentConversationResponseWithoutRuntime(t *testing.T) {
	response := buildSubagentConversationResponse(nil, "subturn-1", "")
	if response.RuntimeAvailable {
		t.Fatal("RuntimeAvailable = true, want false")
	}
	if response.Found {
		t.Fatal("Found = true, want false")
	}
	if response.Conversation != nil {
		t.Fatalf("Conversation = %+v, want nil", response.Conversation)
	}
}

func TestBuildSubagentConversationResponseMissingSubagent(t *testing.T) {
	response := buildSubagentConversationResponse(nil, "subturn-1", "")
	payload, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != `{"runtime_available":false,"found":false}` {
		t.Fatalf("payload = %s", payload)
	}
}
