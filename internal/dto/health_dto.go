package dto

// HealthIntegrityEventDTO describes one persisted server integrity risk event.
// HealthIntegrityEventDTO 描述一条持久化的服务端完整性风险事件。
type HealthIntegrityEventDTO struct {
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	Severity  string            `json:"severity"`
	CreatedAt string            `json:"createdAt"`
	Message   string            `json:"message"`
	Details   map[string]string `json:"details,omitempty"`
}

// HealthIntegrityDTO is the integrity section exposed by /api/health.
// HealthIntegrityDTO 是 /api/health 暴露的完整性状态段。
type HealthIntegrityDTO struct {
	Status              string                    `json:"status"` // healthy | risk | unknown
	Available           bool                      `json:"available"`
	RunningSince        string                    `json:"runningSince,omitempty"`
	LastCleanShutdownAt string                    `json:"lastCleanShutdownAt,omitempty"`
	Events              []HealthIntegrityEventDTO `json:"events"`
}
