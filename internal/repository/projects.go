package repository

import (
	"fmt"
	"time"

	"github.com/nickquirk/life-dashboard-server/internal/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ProjectRepository owns both projects and their actions, the way
// RoutineRepository owns routines and routine instances.
type ProjectRepository interface {
	CreateProject(domain.Project) (domain.Project, error)
	GetProjectsByUserID(userID uint, archived bool) ([]domain.ProjectWithStats, error)
	GetProjectByID(userID, projectID uint) (domain.Project, error)
	UpdateProject(userID, projectID uint, updates map[string]interface{}) error
	DeleteProject(userID, projectID uint) error
	ReorderProjects(userID uint, orderedIDs []uint) error

	CreateAction(domain.Action) (domain.Action, error)
	GetActionByID(userID, actionID uint) (domain.Action, error)
	GetActionsByProjectID(userID, projectID uint) ([]domain.Action, error)
	GetReadyActions(userID uint) ([]domain.Action, error)
	UpdateAction(userID, actionID uint, updates map[string]interface{}) error
	NextPosition(userID, projectID uint, stage domain.Stage) (int, error)
	FirstPosition(userID, projectID uint, stage domain.Stage) (int, error)
	ReorderActions(userID, projectID uint, stage domain.Stage, orderedIDs []uint) error
	ReplaceWithActions(userID, actionID uint, children []domain.Action) ([]domain.Action, error)
	DeleteAction(userID, actionID uint) error

	GetGroupsByProjectID(userID, projectID uint) ([]domain.ActionGroup, error)
	GetGroupByID(userID, groupID uint) (domain.ActionGroup, error)
	UpdateGroup(userID, groupID uint, updates map[string]interface{}) error
	CreateEmptyGroup(group domain.ActionGroup) (domain.ActionGroup, error)
	CreateGroupFromAction(userID, actionID uint, group domain.ActionGroup, children []domain.Action) (domain.ActionGroup, []domain.Action, error)
	SetActionGroup(userID, actionID uint, groupID *uint) (domain.Action, error)
	Ungroup(userID, groupID uint) error
	ActiveGroupColors(userID, projectID, exceptGroupID uint) ([]string, error)
	GetStripGroups(userID uint) ([]domain.ActionGroup, error)
	GroupIsComplete(userID, groupID uint) (bool, error)

	CreateWorkSession(ws domain.WorkSession) (domain.WorkSession, error)
	GetWorkSessionByID(userID, id uint) (domain.WorkSession, error)
	GetWorkSessionsInRange(userID uint, start, end time.Time) ([]domain.WorkSession, error)
	UpdateWorkSession(userID, id uint, updates map[string]interface{}) error
	DeleteWorkSession(userID, id uint) error
	CompleteActionInWorkSession(userID, actionID, workSessionID uint) (domain.Action, error)
}

type GormProjectRepository struct {
	Db *gorm.DB
}

// --- PROJECTS ---

// CreateProject puts the new project last in the sidebar.
func (r *GormProjectRepository) CreateProject(project domain.Project) (domain.Project, error) {
	var last *int
	if err := r.Db.Model(&domain.Project{}).
		Where("user_id = ?", project.UserID).
		Select("MAX(position)").Scan(&last).Error; err != nil {
		return domain.Project{}, err
	}
	if last != nil {
		project.Position = *last + 1
	}
	err := r.Db.Create(&project).Error
	return project, err
}

func (r *GormProjectRepository) GetProjectsByUserID(userID uint, archived bool) ([]domain.ProjectWithStats, error) {
	projects := make([]domain.ProjectWithStats, 0)
	err := r.Db.
		Table("projects AS p").
		Select(`
			p.*,
			COALESCE(SUM(CASE WHEN a.id IS NOT NULL AND (g.id IS NULL OR g.is_pinned = ?) THEN 1 ELSE 0 END), 0) AS action_count,
			COALESCE(SUM(CASE WHEN a.stage = ? AND (g.id IS NULL OR g.is_pinned = ?) THEN 1 ELSE 0 END), 0) AS done_count,
			COALESCE(SUM(CASE WHEN g.is_pinned = ? AND a.stage <> ? THEN 1 ELSE 0 END), 0) AS ongoing_open_count
		`, false, domain.StageDone, false, true, domain.StageDone).
		Joins("LEFT JOIN actions AS a ON a.project_id = p.id AND a.deleted_at IS NULL").
		// Pinned groups are ongoing: their actions are left out of progress
		// and counted as ongoing instead. A missing group counts as ungrouped
		Joins("LEFT JOIN action_groups AS g ON g.id = a.group_id AND g.deleted_at IS NULL").
		Where("p.user_id = ? AND p.deleted_at IS NULL AND p.is_archived = ?", userID, archived).
		Group("p.id").
		Order("p.position ASC").Order("p.created_at ASC").
		Scan(&projects).Error
	if err != nil {
		return nil, err
	}
	return projects, nil
}

func (r *GormProjectRepository) GetProjectByID(userID, projectID uint) (domain.Project, error) {
	var project domain.Project
	if err := r.Db.Where("id = ? AND user_id = ?", projectID, userID).First(&project).Error; err != nil {
		return domain.Project{}, gorm.ErrRecordNotFound
	}
	return project, nil
}

func (r *GormProjectRepository) UpdateProject(userID, projectID uint, updates map[string]interface{}) error {
	result := r.Db.Model(&domain.Project{}).Where("id = ? AND user_id = ?", projectID, userID).Updates(updates)
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return result.Error
}

// ReorderProjects sets the order of the user's active projects. Like
// ReorderActions, the whole list must be sent.
func (r *GormProjectRepository) ReorderProjects(userID uint, orderedIDs []uint) error {
	return r.Db.Transaction(func(tx *gorm.DB) error {
		active := tx.Model(&domain.Project{}).Where("user_id = ? AND is_archived = ?", userID, false)
		var listSize, matched int64
		if err := active.Session(&gorm.Session{}).Count(&listSize).Error; err != nil {
			return err
		}
		if len(orderedIDs) > 0 {
			if err := active.Session(&gorm.Session{}).Where("id IN ?", orderedIDs).Count(&matched).Error; err != nil {
				return err
			}
		}
		if matched != int64(len(orderedIDs)) || matched != listSize {
			return fmt.Errorf("%w: orderedIds must list every active project once", domain.ErrInvalidInput)
		}
		for i, id := range orderedIDs {
			if err := tx.Model(&domain.Project{}).Where("id = ?", id).Update("position", i).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteProject deletes the project and every action, Work session and group
// in it in one transaction. Actions go before
// Work sessions so no action is left pointing at a deleted session.
func (r *GormProjectRepository) DeleteProject(userID, projectID uint) error {
	return r.Db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Unscoped().
			Where("project_id = ? AND user_id = ?", projectID, userID).
			Delete(&domain.Action{}).Error; err != nil {
			return err
		}
		if err := tx.Unscoped().
			Where("project_id = ? AND user_id = ?", projectID, userID).
			Delete(&domain.WorkSession{}).Error; err != nil {
			return err
		}
		if err := tx.Unscoped().
			Where("project_id = ? AND user_id = ?", projectID, userID).
			Delete(&domain.ActionGroup{}).Error; err != nil {
			return err
		}
		result := tx.Unscoped().Where("id = ? AND user_id = ?", projectID, userID).Delete(&domain.Project{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// --- ACTIONS ---

func (r *GormProjectRepository) CreateAction(action domain.Action) (domain.Action, error) {
	if _, err := r.GetProjectByID(action.UserID, action.ProjectID); err != nil {
		return domain.Action{}, gorm.ErrRecordNotFound
	}
	err := r.Db.Transaction(func(tx *gorm.DB) error {
		if action.GroupID != nil {
			if _, err := groupInProject(tx, action.UserID, *action.GroupID, action.ProjectID); err != nil {
				return err
			}
		}
		return tx.Omit("Project").Create(&action).Error
	})
	return action, err
}

func (r *GormProjectRepository) GetActionByID(userID, actionID uint) (domain.Action, error) {
	var action domain.Action
	if err := r.Db.Where("id = ? AND user_id = ?", actionID, userID).First(&action).Error; err != nil {
		return domain.Action{}, gorm.ErrRecordNotFound
	}
	return action, nil
}

// GetActionsByProjectID returns a project's whole board, sorted by position.
func (r *GormProjectRepository) GetActionsByProjectID(userID, projectID uint) ([]domain.Action, error) {
	if _, err := r.GetProjectByID(userID, projectID); err != nil {
		return nil, err
	}
	actions := make([]domain.Action, 0)
	err := r.Db.
		Where("project_id = ? AND user_id = ?", projectID, userID).
		Order("position ASC").Order("updated_at ASC").Order("id ASC").
		Find(&actions).Error
	return actions, err
}

// GetReadyActions returns every ready action across the user's active
// (non-archived) projects, for the Plan sidebar.
func (r *GormProjectRepository) GetReadyActions(userID uint) ([]domain.Action, error) {
	actions := make([]domain.Action, 0)
	err := r.Db.Preload("Project").
		Joins("JOIN projects ON projects.id = actions.project_id AND projects.deleted_at IS NULL").
		Where("actions.user_id = ? AND actions.stage = ? AND projects.is_archived = ?", userID, domain.StageReady, false).
		Order("actions.project_id ASC").Order("actions.position ASC").
		Find(&actions).Error
	return actions, err
}

func (r *GormProjectRepository) UpdateAction(userID, actionID uint, updates map[string]interface{}) error {
	result := r.Db.Model(&domain.Action{}).Where("id = ? AND user_id = ?", actionID, userID).Updates(updates)
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return result.Error
}

// NextPosition is the position that appends to the end of a stage's column.
func (r *GormProjectRepository) NextPosition(userID, projectID uint, stage domain.Stage) (int, error) {
	return nextPosition(r.Db, userID, projectID, stage)
}

func nextPosition(db *gorm.DB, userID, projectID uint, stage domain.Stage) (int, error) {
	var next int
	err := db.Model(&domain.Action{}).
		Select("COALESCE(MAX(position), -1) + 1").
		Where("user_id = ? AND project_id = ? AND stage = ?", userID, projectID, stage).
		Scan(&next).Error
	return next, err
}

// FirstPosition is the position that puts an action at the top of a stage's
// column. It can go below zero.
func (r *GormProjectRepository) FirstPosition(userID, projectID uint, stage domain.Stage) (int, error) {
	var first int
	err := r.Db.Model(&domain.Action{}).
		Select("COALESCE(MIN(position), 1) - 1").
		Where("user_id = ? AND project_id = ? AND stage = ?", userID, projectID, stage).
		Scan(&first).Error
	return first, err
}

func (r *GormProjectRepository) ReorderActions(userID, projectID uint, stage domain.Stage, orderedIDs []uint) error {
	return r.Db.Transaction(func(tx *gorm.DB) error {
		var project domain.Project
		if err := tx.Where("id = ? AND user_id = ?", projectID, userID).First(&project).Error; err != nil {
			return gorm.ErrRecordNotFound
		}
		// Unlike note items, the whole column must be sent: a partial list
		// would leave the unlisted actions sharing positions with listed ones.
		var columnSize, matched int64
		if err := tx.Model(&domain.Action{}).
			Where("project_id = ? AND stage = ?", projectID, stage).
			Count(&columnSize).Error; err != nil {
			return err
		}
		if len(orderedIDs) > 0 {
			if err := tx.Model(&domain.Action{}).
				Where("id IN ? AND project_id = ? AND stage = ?", orderedIDs, projectID, stage).
				Count(&matched).Error; err != nil {
				return err
			}
		}
		if matched != int64(len(orderedIDs)) {
			return fmt.Errorf("%w: some action IDs do not belong to this project and stage", domain.ErrInvalidInput)
		}
		if matched != columnSize {
			return fmt.Errorf("%w: orderedIds must list every action in %s", domain.ErrInvalidInput, stage)
		}
		for i, id := range orderedIDs {
			if err := tx.Model(&domain.Action{}).Where("id = ?", id).Update("position", i).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// ReplaceWithActions breaks an action down: the original is deleted and the
// children are appended, in order, to the end of their stage's column. They
// stay in the original's group, if it had one. All or nothing.
func (r *GormProjectRepository) ReplaceWithActions(userID, actionID uint, children []domain.Action) ([]domain.Action, error) {
	var created []domain.Action
	err := r.Db.Transaction(func(tx *gorm.DB) error {
		original, err := firstAction(tx, userID, actionID)
		if err != nil {
			return err
		}
		if err := fallBackActionSessions(tx, userID, actionID, original.GroupID); err != nil {
			return err
		}
		created, err = replaceAction(tx, original, children, original.GroupID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// firstAction locks the action row (FOR UPDATE), so a Work session being
// booked for it either commits first (and is then rewritten) or waits.
func firstAction(tx *gorm.DB, userID, actionID uint) (domain.Action, error) {
	var a domain.Action
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ?", actionID, userID).First(&a).Error; err != nil {
		return domain.Action{}, gorm.ErrRecordNotFound
	}
	return a, nil
}

// replaceAction deletes original and creates children in its project and in
// groupID, appended to the end of their stage's column.
func replaceAction(tx *gorm.DB, original domain.Action, children []domain.Action, groupID *uint) ([]domain.Action, error) {
	if err := tx.Unscoped().Delete(&original).Error; err != nil {
		return nil, err
	}
	created := make([]domain.Action, 0, len(children))
	positions := map[domain.Stage]int{}
	for _, child := range children {
		child.UserID = original.UserID
		child.ProjectID = original.ProjectID
		child.GroupID = groupID
		pos, ok := positions[child.Stage]
		if !ok {
			var err error
			if pos, err = nextPosition(tx, original.UserID, original.ProjectID, child.Stage); err != nil {
				return nil, err
			}
		}
		child.Position = pos
		positions[child.Stage] = pos + 1
		if err := tx.Omit("Project").Create(&child).Error; err != nil {
			return nil, err
		}
		created = append(created, child)
	}
	return created, nil
}

// DeleteAction deletes an action. Its Work sessions fall back to its group,
// or its project.
func (r *GormProjectRepository) DeleteAction(userID, actionID uint) error {
	return r.Db.Transaction(func(tx *gorm.DB) error {
		action, err := firstAction(tx, userID, actionID)
		if err != nil {
			return err
		}
		if err := fallBackActionSessions(tx, userID, actionID, action.GroupID); err != nil {
			return err
		}
		return tx.Unscoped().Delete(&action).Error
	})
}

// fallBackActionSessions rescopes an action's Work sessions to groupID (nil =
// the project) before the action goes. They're relabelled by it.
func fallBackActionSessions(tx *gorm.DB, userID, actionID uint, groupID *uint) error {
	return tx.Model(&domain.WorkSession{}).
		Where("action_id = ? AND user_id = ?", actionID, userID).
		Updates(map[string]interface{}{"action_id": nil, "group_id": groupID}).Error
}

// --- GROUPS ---

func (r *GormProjectRepository) GetGroupsByProjectID(userID, projectID uint) ([]domain.ActionGroup, error) {
	groups := make([]domain.ActionGroup, 0)
	err := r.Db.
		Where("project_id = ? AND user_id = ?", projectID, userID).
		Order("created_at ASC").Order("id ASC").
		Find(&groups).Error
	return groups, err
}

func (r *GormProjectRepository) GetGroupByID(userID, groupID uint) (domain.ActionGroup, error) {
	var group domain.ActionGroup
	if err := r.Db.Where("id = ? AND user_id = ?", groupID, userID).First(&group).Error; err != nil {
		return domain.ActionGroup{}, gorm.ErrRecordNotFound
	}
	return group, nil
}

func (r *GormProjectRepository) UpdateGroup(userID, groupID uint, updates map[string]interface{}) error {
	result := r.Db.Model(&domain.ActionGroup{}).Where("id = ? AND user_id = ?", groupID, userID).Updates(updates)
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return result.Error
}

// CreateEmptyGroup makes a group with no actions (New group). The caller has
// checked the project is the user's.
func (r *GormProjectRepository) CreateEmptyGroup(group domain.ActionGroup) (domain.ActionGroup, error) {
	err := r.Db.Create(&group).Error
	return group, err
}

// CreateGroupFromAction is a break down that also creates a group, in the
// original's project, for the children. All or nothing.
func (r *GormProjectRepository) CreateGroupFromAction(userID, actionID uint, group domain.ActionGroup, children []domain.Action) (domain.ActionGroup, []domain.Action, error) {
	var created []domain.Action
	err := r.Db.Transaction(func(tx *gorm.DB) error {
		original, err := firstAction(tx, userID, actionID)
		if err != nil {
			return err
		}
		group.UserID = userID
		group.ProjectID = original.ProjectID
		if err := tx.Create(&group).Error; err != nil {
			return err
		}
		if err := fallBackActionSessions(tx, userID, actionID, &group.ID); err != nil {
			return err
		}
		created, err = replaceAction(tx, original, children, &group.ID)
		return err
	})
	if err != nil {
		return domain.ActionGroup{}, nil, err
	}
	return group, created, nil
}

// SetActionGroup moves an action into groupID (nil = out of its group). The
// group it left stays, even if empty. groupID must be in the action's
// project, else not found.
func (r *GormProjectRepository) SetActionGroup(userID, actionID uint, groupID *uint) (domain.Action, error) {
	var action domain.Action
	err := r.Db.Transaction(func(tx *gorm.DB) error {
		var err error
		if action, err = firstAction(tx, userID, actionID); err != nil {
			return err
		}
		if groupID != nil {
			if _, err := groupInProject(tx, userID, *groupID, action.ProjectID); err != nil {
				return err
			}
		}
		if err := tx.Model(&action).Omit("Project").Update("group_id", groupID).Error; err != nil {
			return err
		}
		action.GroupID = groupID
		return nil
	})
	return action, err
}

// Ungroup removes a group and leaves its actions where they are, ungrouped.
// Its Work sessions, past and future, become Work sessions for the project.
func (r *GormProjectRepository) Ungroup(userID, groupID uint) error {
	return r.Db.Transaction(func(tx *gorm.DB) error {
		// Lock first, so a concurrent move into the group waits for us and
		// then finds it gone. Delete last: work_sessions.group_id is a foreign
		// key, so its Work sessions must let go of it before it goes.
		var group domain.ActionGroup
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ?", groupID, userID).First(&group).Error; err != nil {
			return gorm.ErrRecordNotFound
		}
		if err := tx.Model(&domain.Action{}).
			Where("group_id = ? AND user_id = ?", groupID, userID).
			Update("group_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Model(&domain.WorkSession{}).
			Where("group_id = ? AND user_id = ?", groupID, userID).
			Update("group_id", nil).Error; err != nil {
			return err
		}
		return tx.Unscoped().Delete(&group).Error
	})
}

// ActiveGroupColors is the colour of each group on the board that holds one:
// active (empty, or with an unfinished action) or pinned. It leaves out
// exceptGroupID (0 leaves none out). Unpinned completed groups have given
// their colour back, so they don't count.
func (r *GormProjectRepository) ActiveGroupColors(userID, projectID, exceptGroupID uint) ([]string, error) {
	colors := make([]string, 0)
	err := r.Db.
		Table("action_groups AS g").
		Joins("LEFT JOIN actions AS a ON a.group_id = g.id AND a.deleted_at IS NULL").
		Where("g.user_id = ? AND g.project_id = ? AND g.id <> ? AND g.deleted_at IS NULL", userID, projectID, exceptGroupID).
		Group("g.id, g.color, g.is_pinned").
		Scopes(onStrip).
		Order("g.id ASC").
		Pluck("g.color", &colors).Error
	if err != nil {
		return nil, err
	}
	return colors, nil
}

// onStrip keeps the groups on their board's strip: pinned, empty, or with an
// unfinished action. It expects action_groups AS g left-joined to actions AS a,
// grouped by the group.
func onStrip(db *gorm.DB) *gorm.DB {
	return db.Having("g.is_pinned = ? OR COUNT(a.id) = 0 OR SUM(CASE WHEN a.stage <> ? THEN 1 ELSE 0 END) > 0", true, domain.StageDone)
}

// GetStripGroups is every group on the strip of the user's non-archived
// projects, in strip order (pinned first, then by creation) within each project.
func (r *GormProjectRepository) GetStripGroups(userID uint) ([]domain.ActionGroup, error) {
	groups := make([]domain.ActionGroup, 0)
	err := r.Db.
		Table("action_groups AS g").
		Select("g.*").
		Joins("JOIN projects AS p ON p.id = g.project_id AND p.deleted_at IS NULL AND p.is_archived = ?", false).
		Joins("LEFT JOIN actions AS a ON a.group_id = g.id AND a.deleted_at IS NULL").
		Where("g.user_id = ? AND g.deleted_at IS NULL", userID).
		Group("g.id").
		Scopes(onStrip).
		Order("g.project_id ASC").Order("g.is_pinned DESC").Order("g.created_at ASC").Order("g.id ASC").
		Find(&groups).Error
	return groups, err
}

// GroupIsComplete reports whether the group has actions and all of them are
// done. Completion is never stored; this works it out.
func (r *GormProjectRepository) GroupIsComplete(userID, groupID uint) (bool, error) {
	var counts struct {
		Total      int64
		Unfinished int64
	}
	err := r.Db.Model(&domain.Action{}).
		Select("COUNT(*) AS total, COALESCE(SUM(CASE WHEN stage <> ? THEN 1 ELSE 0 END), 0) AS unfinished", domain.StageDone).
		Where("group_id = ? AND user_id = ?", groupID, userID).
		Scan(&counts).Error
	if err != nil {
		return false, err
	}
	return counts.Total > 0 && counts.Unfinished == 0, nil
}

// groupInProject locks the group row (FOR UPDATE) so it can't be removed
// before the caller's transaction commits an action into it.
func groupInProject(tx *gorm.DB, userID, groupID, projectID uint) (domain.ActionGroup, error) {
	var group domain.ActionGroup
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ? AND project_id = ?", groupID, userID, projectID).First(&group).Error; err != nil {
		return domain.ActionGroup{}, gorm.ErrRecordNotFound
	}
	return group, nil
}

// --- WORK SESSIONS ---

// CreateWorkSession creates a Work session. The caller has checked the project
// is the user's. A group or action must be in that project, else not found;
// it's locked so a concurrent Ungroup, delete or break down either finishes
// first or rewrites this one too. An action must be in Ready.
func (r *GormProjectRepository) CreateWorkSession(ws domain.WorkSession) (domain.WorkSession, error) {
	err := r.Db.Transaction(func(tx *gorm.DB) error {
		if ws.GroupID != nil {
			if _, err := groupInProject(tx, ws.UserID, *ws.GroupID, ws.ProjectID); err != nil {
				return err
			}
		}
		if ws.ActionID != nil {
			action, err := firstAction(tx, ws.UserID, *ws.ActionID)
			if err != nil || action.ProjectID != ws.ProjectID {
				return gorm.ErrRecordNotFound
			}
			if action.Stage != domain.StageReady {
				return fmt.Errorf("%w: Only Ready actions can be booked", domain.ErrInvalidInput)
			}
		}
		return tx.Omit("Project", "Group", "Action").Create(&ws).Error
	})
	return ws, err
}

// "Done here" lists actions in the order they were ticked
func doneActionsOrder(db *gorm.DB) *gorm.DB {
	return db.Order("completed_at ASC").Order("id ASC")
}

// GetWorkSessionByID returns the Work session with its Project, Group, Action and
// the actions ticked off in it.
func (r *GormProjectRepository) GetWorkSessionByID(userID, id uint) (domain.WorkSession, error) {
	var ws domain.WorkSession
	if err := r.Db.Preload("Project").Preload("Group").Preload("Action").Preload("DoneActions", doneActionsOrder).
		Where("id = ? AND user_id = ?", id, userID).First(&ws).Error; err != nil {
		return domain.WorkSession{}, gorm.ErrRecordNotFound
	}
	return ws, nil
}

// GetWorkSessionsInRange returns Work sessions whose start falls in
// [start, end], including archived projects', so past days don't empty.
func (r *GormProjectRepository) GetWorkSessionsInRange(userID uint, start, end time.Time) ([]domain.WorkSession, error) {
	sessions := make([]domain.WorkSession, 0)
	err := r.Db.Preload("Project").Preload("Group").Preload("Action").Preload("DoneActions", doneActionsOrder).
		Where("user_id = ? AND date >= ? AND date <= ?", userID, start, end).
		Order("date ASC").Order("id ASC").
		Find(&sessions).Error
	return sessions, err
}

func (r *GormProjectRepository) UpdateWorkSession(userID, id uint, updates map[string]interface{}) error {
	result := r.Db.Model(&domain.WorkSession{}).Where("id = ? AND user_id = ?", id, userID).Updates(updates)
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return result.Error
}

// DeleteWorkSession hard-deletes a Work session. Its actions stay done and
// lose the link, deleted ones included (no DB foreign key does this for us).
func (r *GormProjectRepository) DeleteWorkSession(userID, id uint) error {
	return r.Db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Unscoped().Model(&domain.Action{}).
			Where("work_session_id = ? AND user_id = ?", id, userID).
			Update("work_session_id", nil).Error; err != nil {
			return err
		}
		result := tx.Unscoped().Where("id = ? AND user_id = ?", id, userID).Delete(&domain.WorkSession{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// CompleteActionInWorkSession ticks an action off inside a Work session and
// links it there. The session row is locked, so a concurrent delete either
// finishes first (not found) or waits and then clears this link too. The
// action must be in the session's scope; the caller checks its stage.
func (r *GormProjectRepository) CompleteActionInWorkSession(userID, actionID, workSessionID uint) (domain.Action, error) {
	var action domain.Action
	err := r.Db.Transaction(func(tx *gorm.DB) error {
		var ws domain.WorkSession
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ?", workSessionID, userID).First(&ws).Error; err != nil {
			return gorm.ErrRecordNotFound
		}
		if err := tx.Where("id = ? AND user_id = ?", actionID, userID).First(&action).Error; err != nil {
			return gorm.ErrRecordNotFound
		}
		inGroup := ws.GroupID == nil || (action.GroupID != nil && *action.GroupID == *ws.GroupID)
		isAction := ws.ActionID == nil || *ws.ActionID == action.ID
		if action.ProjectID != ws.ProjectID || !inGroup || !isAction {
			return fmt.Errorf("%w: This action isn't part of this Work session", domain.ErrInvalidInput)
		}
		if err := tx.Model(&action).Updates(map[string]interface{}{
			"stage":           domain.StageDone,
			"completed_at":    time.Now().UTC(),
			"work_session_id": workSessionID,
		}).Error; err != nil {
			return err
		}
		// Hand back the action as stored
		return tx.First(&action, action.ID).Error
	})
	return action, err
}
