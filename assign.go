package main

import (
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Wi-Fi logins and mess codes: one each, given out in file order and never passed on to someone else.

type wifiLogin struct {
	ID       string `db:"id" json:"-"`
	SSID     string `db:"ssid" json:"ssid"`
	Username string `db:"username" json:"username"`
	Password string `db:"password" json:"password"`
}

type mealCode struct {
	Meal string `db:"meal" json:"meal_id"`
	Code string `db:"code" json:"code"`
}

var errNoneLeft = errors.New("the list is used up")

func wifiOf(db dbx.Builder, person string) (*wifiLogin, error) {
	return one[wifiLogin](db.Select("id", "ssid", "username", "password").From("wifi_logins").Where(dbx.HashExp{"person": person, "faulty": false}))
}

// giveNext gives the next free row of a table to this person. Call it inside a transaction, so
// two people can't take the same row.
func giveNext(tx core.App, table string, only dbx.HashExp, person string, now time.Time) error {
	free := dbx.HashExp{"person": "", "faulty": false}
	for k, v := range only {
		free[k] = v
	}
	row, err := one[struct {
		ID string `db:"id"`
	}](tx.DB().Select("id").From(table).Where(free).OrderBy("position"))
	if err != nil {
		return err
	}
	if row == nil {
		return errNoneLeft
	}
	_, err = tx.DB().Update(table, dbx.Params{"person": person, "assigned_at": stamp(now)}, dbx.HashExp{"id": row.ID}).Execute()
	return err
}

func assignWifi(app core.App, person string, now time.Time) (*wifiLogin, error) {
	w, err := wifiOf(app.DB(), person)
	if err != nil || w != nil {
		return w, err
	}
	err = app.RunInTransaction(func(tx core.App) error {
		if w, err = wifiOf(tx.DB(), person); err != nil || w != nil { // another phone was faster
			return err
		}
		if err := giveNext(tx, "wifi_logins", nil, person, now); err != nil {
			return err
		}
		w, err = wifiOf(tx.DB(), person)
		return err
	})
	return w, err
}

func mealsOf(db dbx.Builder, person string) ([]mealCode, error) {
	out := []mealCode{}
	return out, db.Select("c.meal", "c.code").From("mess_codes c").InnerJoin("meals m", dbx.NewExp("m.key = c.meal")).
		Where(dbx.HashExp{"c.person": person, "c.faulty": false}).OrderBy("m.position", "m.starts_at").All(&out)
}

func mealKeys(db dbx.Builder) (keys []string, err error) {
	err = db.Select("key").From("meals").OrderBy("position", "starts_at").Column(&keys)
	return
}

// assignMeals gives one code per meal. A meal whose list is used up is left out until more are imported.
func assignMeals(app core.App, person string, now time.Time) ([]mealCode, error) {
	keys, err := mealKeys(app.DB())
	if err != nil {
		return nil, err
	}
	have, err := mealsOf(app.DB(), person)
	if err != nil || len(have) >= len(keys) {
		return have, err
	}
	err = app.RunInTransaction(func(tx core.App) error {
		if have, err = mealsOf(tx.DB(), person); err != nil {
			return err
		}
		got := map[string]bool{}
		for _, c := range have {
			got[c.Meal] = true
		}
		for _, k := range keys {
			if got[k] {
				continue
			}
			if err := giveNext(tx, "mess_codes", dbx.HashExp{"meal": k}, person, now); err != nil && !errors.Is(err, errNoneLeft) {
				return err
			}
		}
		have, err = mealsOf(tx.DB(), person)
		return err
	})
	return have, err
}

func (s *Server) myWifi(_ *core.RequestEvent, me *Caller) (any, error) {
	if why := me.wifiBlocker(); why != "" {
		return obj{"status": why, "wifi": nil}, nil
	}
	w, err := assignWifi(s.app, me.ID, s.now())
	if errors.Is(err, errNoneLeft) {
		return obj{"status": "NONE_LEFT", "wifi": nil}, nil
	}
	if err != nil {
		return nil, err
	}
	return obj{"status": "ASSIGNED", "wifi": w}, nil
}

func (s *Server) myMeals(_ *core.RequestEvent, me *Caller) (any, error) {
	if !me.Meals || !me.Unlocked {
		return obj{"meals": []mealCode{}}, nil
	}
	codes, err := assignMeals(s.app, me.ID, s.now())
	if err != nil {
		return nil, err
	}
	return obj{"meals": codes}, nil
}

// replaceFaulty marks this person's current row as faulty and gives them the next one.
// If none is left, nothing changes.
func replaceFaulty(app core.App, table string, only dbx.HashExp, person string, now time.Time) error {
	return app.RunInTransaction(func(tx core.App) error {
		mine := dbx.HashExp{"person": person, "faulty": false}
		for k, v := range only {
			mine[k] = v
		}
		res, err := tx.DB().Update(table, dbx.Params{"faulty": true}, mine).Execute()
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errors.New("this person has nothing to replace yet")
		}
		return giveNext(tx, table, only, person, now)
	})
}

// addAudit writes one line to the audit log.
func addAudit(app core.App, now time.Time, actor, action, target string) error {
	_, err := app.NonconcurrentDB().Insert("audit", dbx.Params{"id": core.GenerateDefaultRandomId(), "at": stamp(now), "actor": actor, "action": action, "target": target}).Execute()
	return err
}
