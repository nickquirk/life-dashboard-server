package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type validator interface{ Validate() error }

func TestProjectsValidation(t *testing.T) {
	now := time.Now()
	longTitle := strings.Repeat("a", maxProjectTitleLen+1)

	tests := []struct {
		name    string
		req     validator
		wantErr string // "" = valid
	}{
		{"create project ok", &CreateProjectRequest{Title: "Garden", Color: "green"}, ""},
		{"create project blank title", &CreateProjectRequest{Title: "   ", Color: "green"}, "title is required"},
		{"create project long title", &CreateProjectRequest{Title: longTitle, Color: "green"}, "title must be"},
		{"create project missing color", &CreateProjectRequest{Title: "Garden"}, "color"},
		{"create project non-swatch color", &CreateProjectRequest{Title: "Garden", Color: "slate"}, "color"},

		{"update project empty ok", &UpdateProjectRequest{}, ""},
		{"update project blank title", &UpdateProjectRequest{Title: ptrStr(" ")}, "title is required"},
		{"update project bad color", &UpdateProjectRequest{Color: ptrStr("red")}, "color"},
		{"update project good color", &UpdateProjectRequest{Color: ptrStr("indigo")}, ""},

		{"create action ok", &CreateActionRequest{Title: "buy compost"}, ""},
		{"create action with duration", &CreateActionRequest{Title: "x", DurationMins: ptrInt(30)}, ""},
		{"create action blank title", &CreateActionRequest{Title: ""}, "title is required"},
		{"create action long notes", &CreateActionRequest{Title: "x", Notes: strings.Repeat("a", maxActionNotesLen+1)}, "notes"},
		{"create action zero duration", &CreateActionRequest{Title: "x", DurationMins: ptrInt(0)}, "durationMins"},
		{"create action huge duration", &CreateActionRequest{Title: "x", DurationMins: ptrInt(1441)}, "durationMins"},
		{"create action max duration", &CreateActionRequest{Title: "x", DurationMins: ptrInt(1440)}, ""},

		{"update action empty ok", &UpdateActionRequest{}, ""},
		{"update action clear duration ok", &UpdateActionRequest{DurationMins: NullableInt{Set: true}}, ""},
		{"update action bad duration", &UpdateActionRequest{DurationMins: NullableInt{Set: true, Value: ptrInt(-5)}}, "durationMins"},
		{"update action blank title", &UpdateActionRequest{Title: ptrStr("")}, "title is required"},

		{"change stage refine", &ChangeStageRequest{Stage: StageRefine}, ""},
		{"change stage unknown stage rejected", &ChangeStageRequest{Stage: "scheduled"}, "stage"},
		{"change stage done rejected", &ChangeStageRequest{Stage: StageDone}, "stage"},
		{"change stage unknown rejected", &ChangeStageRequest{Stage: "nope"}, "stage"},

		{"reorder ready", &ReorderActionsRequest{Stage: StageReady}, ""},
		{"reorder unknown stage rejected", &ReorderActionsRequest{Stage: "scheduled"}, "reordered"},

		{"break down ok", &BreakDownActionRequest{Titles: []string{"a", "b"}}, ""},
		{"break down one title", &BreakDownActionRequest{Titles: []string{"a"}}, "at least"},
		{"break down blank title", &BreakDownActionRequest{Titles: []string{"a", " "}}, "title is required"},

		{"create group ok", &CreateGroupRequest{Titles: []string{"a", "b"}, Color: "blue"}, ""},
		{"create group one title", &CreateGroupRequest{Titles: []string{"a"}, Color: "blue"}, "at least"},
		{"create group blank title", &CreateGroupRequest{Titles: []string{"a", ""}, Color: "blue"}, "title is required"},
		{"create group no color ok", &CreateGroupRequest{Titles: []string{"a", "b"}}, ""},
		{"create group bad color", &CreateGroupRequest{Titles: []string{"a", "b"}, Color: "red"}, "color"},

		{"update group empty", &UpdateGroupRequest{}, "nothing to update"},
		{"update group title ok", &UpdateGroupRequest{Title: ptrStr("Beds")}, ""},
		{"update group blank title", &UpdateGroupRequest{Title: ptrStr(" ")}, "title is required"},
		{"update group bad color", &UpdateGroupRequest{Color: ptrStr("red")}, "color"},
		{"update group good color", &UpdateGroupRequest{Color: ptrStr("pink")}, ""},
		{"update group gray", &UpdateGroupRequest{Color: ptrStr("gray")}, "gray"},
		{"create group gray", &CreateGroupRequest{Titles: []string{"a", "b"}, Color: "gray"}, "gray"},

		{"set group null ok", &SetActionGroupRequest{}, ""},
		{"set group ok", &SetActionGroupRequest{GroupID: ptrUint(3)}, ""},
		{"set group zero", &SetActionGroupRequest{GroupID: ptrUint(0)}, "groupId"},
		{"create action zero group", &CreateActionRequest{Title: "x", GroupID: ptrUint(0)}, "groupId"},

		{"complete action plain ok", &CompleteActionRequest{}, ""},
		{"complete action in work session ok", &CompleteActionRequest{WorkSessionID: ptrUint(4)}, ""},
		{"complete action zero work session", &CompleteActionRequest{WorkSessionID: ptrUint(0)}, "workSessionId"},
		{"create work session ok", &CreateWorkSessionRequest{Date: &now, DurationMins: 60}, ""},
		{"create work session with group", &CreateWorkSessionRequest{Date: &now, DurationMins: 60, GroupID: ptrUint(3)}, ""},
		{"create work session no date", &CreateWorkSessionRequest{DurationMins: 60}, "date is required"},
		{"create work session zero duration", &CreateWorkSessionRequest{Date: &now}, "durationMins"},
		{"create work session huge duration", &CreateWorkSessionRequest{Date: &now, DurationMins: 1441}, "durationMins"},
		{"create work session zero group", &CreateWorkSessionRequest{Date: &now, DurationMins: 60, GroupID: ptrUint(0)}, "groupId"},
		{"create work session with action", &CreateWorkSessionRequest{Date: &now, DurationMins: 60, ActionID: ptrUint(5)}, ""},
		{"create work session zero action", &CreateWorkSessionRequest{Date: &now, DurationMins: 60, ActionID: ptrUint(0)}, "actionId"},
		{"create work session group and action", &CreateWorkSessionRequest{Date: &now, DurationMins: 60, GroupID: ptrUint(3), ActionID: ptrUint(5)}, "not both"},
		{"update work session empty", &UpdateWorkSessionRequest{}, "nothing to update"},
		{"update work session date only", &UpdateWorkSessionRequest{Date: &now}, ""},
		{"update work session duration only", &UpdateWorkSessionRequest{DurationMins: ptrInt(90)}, ""},
		{"update work session bad duration", &UpdateWorkSessionRequest{DurationMins: ptrInt(0)}, "durationMins"},
		{"update work session zero date", &UpdateWorkSessionRequest{Date: &time.Time{}}, "date is required"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrInvalidInput))
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestProjectsValidation_TrimsTitles(t *testing.T) {
	p := CreateProjectRequest{Title: "  Garden  ", Color: "blue"}
	require.NoError(t, p.Validate())
	assert.Equal(t, "Garden", p.Title)

	b := BreakDownActionRequest{Titles: []string{" a ", "b "}}
	require.NoError(t, b.Validate())
	assert.Equal(t, []string{"a", "b"}, b.Titles)

	g := CreateGroupRequest{Titles: []string{" a ", "b "}, Color: "blue"}
	require.NoError(t, g.Validate())
	assert.Equal(t, []string{"a", "b"}, g.Titles)
}

func TestPickSwatch(t *testing.T) {
	assert.Equal(t, "blue", PickSwatch(nil))
	assert.Equal(t, "yellow", PickSwatch([]string{"blue", "green"}))
	// every colour used once: back to the first, never gray
	assert.Equal(t, "blue", PickSwatch([]string{"blue", "green", "yellow", "orange", "pink", "indigo"}))
	assert.Equal(t, "green", PickSwatch([]string{"gray", "blue", "gray"}))
	// all taken: repeat the least used
	assert.Equal(t, "green", PickSwatch([]string{"blue", "blue", "green", "yellow", "yellow", "orange", "pink", "indigo", "gray", "gray"}))
}

func ptrUint(v uint) *uint { return &v }

func TestStage(t *testing.T) {
	for _, s := range []Stage{StageBraindump, StageRefine, StageReady} {
		assert.True(t, s.Valid())
		assert.True(t, s.IsBoardStage())
	}
	assert.True(t, StageDone.Valid())
	assert.False(t, StageDone.IsBoardStage())
	assert.False(t, Stage("scheduled").Valid())
	assert.False(t, Stage("nope").Valid())
}

func TestNullableInt_Unmarshal(t *testing.T) {
	var absent, null, set UpdateActionRequest
	require.NoError(t, json.Unmarshal([]byte(`{}`), &absent))
	require.NoError(t, json.Unmarshal([]byte(`{"durationMins":null}`), &null))
	require.NoError(t, json.Unmarshal([]byte(`{"durationMins":45}`), &set))

	assert.False(t, absent.DurationMins.Set)
	assert.True(t, null.DurationMins.Set)
	assert.Nil(t, null.DurationMins.Value)
	assert.True(t, set.DurationMins.Set)
	require.NotNil(t, set.DurationMins.Value)
	assert.Equal(t, 45, *set.DurationMins.Value)

	var bad UpdateActionRequest
	assert.Error(t, json.Unmarshal([]byte(`{"durationMins":"soon"}`), &bad))
}
