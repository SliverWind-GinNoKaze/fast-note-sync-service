package dto

type StructureCommitRequest struct {
	Vault      string `json:"vault"`
	Path       string `json:"path"`
	OldPath    string `json:"oldPath"`
	BaseHash   string `json:"baseHash"`
	Context    string `json:"context"`
	ClientOpID string `json:"clientOpId"`
}
