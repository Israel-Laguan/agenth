package tools

import "agentd/internal/queue/planning"

const (
	TaskTypeSummarize   = planning.TaskTypeSummarize
	TaskTypeCodeGen     = planning.TaskTypeCodeGen
	TaskTypeDocQA       = planning.TaskTypeDocQA
	TaskTypeWebResearch = planning.TaskTypeWebResearch
	TaskTypeFullAgent   = planning.TaskTypeFullAgent
)

type TaskClassification = planning.TaskClassification
type TaskClassifier = planning.TaskClassifier
type ToolManifest = planning.ToolManifest

var NewTaskClassifier = planning.NewTaskClassifier
var NewToolManifest = planning.NewToolManifest
var FilterToolsByNames = planning.FilterToolsByNames
var filterToolsByNames = planning.FilterToolsByNames
