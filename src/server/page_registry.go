package server

import (
	"net/http"

	"github.com/apimgr/search/src/common/hubpage"
)

type HubPage = hubpage.Page

func (s *Server) preferencesPages() []HubPage {
	return hubpage.Preferences(s.currentOwnerManager() != nil)
}

func (s *Server) helpPages(r *http.Request) []HubPage {
	return hubpage.Help(s.apiHandler != nil)
}
