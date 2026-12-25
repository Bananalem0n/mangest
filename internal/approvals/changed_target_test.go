package approvals

import (
	"context"
	"testing"
)

// Review follow-up: a bound schedule request whose binding cannot be read
// names no subjects, so who changed them cannot be told. It counts as a
// conflict for everyone (fail closed), so may_decide and
// eligible_approvers do not overstate who may approve, and the claim
// refuses it even where its binding key still matches the live rows.
func TestChangedTargetFailsClosedOnAnUnreadableBinding(t *testing.T) {
	sch := int64(7)
	app := Approval{ID: 3, ProjectID: 1, Kind: KindSchedule, ScheduleID: &sch,
		snapshotID: 1, bindingKey: "k", bindingJSON: "{not json"}
	changed, err := changedTargetIn(context.Background(), nil, app, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Errorf("an unreadable binding leaves nobody out")
	}

	// An unbound request stays apart: the claim refuses it as unbound.
	app.bindingKey, app.bindingJSON = "", ""
	if changed, err := changedTargetIn(context.Background(), nil, app, 2); err != nil || changed {
		t.Errorf("unbound request: changed %v, err %v; want neither", changed, err)
	}
}
