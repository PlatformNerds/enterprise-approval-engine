## 🚀 {{.Title}}
{{- if .Description}}

{{.Description}}
{{- end}}

### Release

- **Version:** `{{.Version}}`
{{- if .Environment}}
- **Environment:** {{.Environment | title}}
{{- end}}
- **Commit:** [{{slice .CommitSHA 0 7}}]({{.CommitURL}})
{{- if .Branch}}
- **Branch:** {{.Branch}}
{{- end}}
- **Requested by:** @{{.Requestor}}
- **Workflow run:** [view]({{.RunURL}})

{{if .EvidenceTable -}}
### Evidence

{{.EvidenceTable}}
{{end -}}
### Before you approve

- [ ] Tested in the previous environment
- [ ] No breaking changes, or a migration plan is ready
- [ ] Stakeholders notified

### Approvals

**Status:** {{.ApprovalStatus}}

{{.GroupsTable}}

Comment `/approve` to approve, or `/deny your reason` to deny.
