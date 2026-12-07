package assistantwire

func init() {
	Routes = append(Routes,
		"POST /api/v1/todos/{id}/evidence/refresh",
	)
}
