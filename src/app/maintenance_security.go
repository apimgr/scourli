package app

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/common/display"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/email"
	"github.com/apimgr/scourli/src/logging"
	"github.com/apimgr/scourli/src/security"
)

var securityStatusOrder = map[string]int{"received": 0, "triaged": 1, "confirmed": 2, "patching": 3, "disclosed": 4, "wont_fix": 5}

var errInvalidSecurityUpdate = errors.New("invalid security report update")

func validateSecurityUpdateFields(status, comment, disclosure, severity string) error {
	if status != "" {
		if _, ok := securityStatusOrder[status]; !ok {
			return fmt.Errorf("%w: %s", errInvalidSecurityUpdate, serverCLITf("server_cli.security.invalid_status_value", "status", status))
		}
	}
	if len([]rune(comment)) > 2000 {
		return fmt.Errorf("%w: %s", errInvalidSecurityUpdate, serverCLIText("server_cli.security.comment_too_long"))
	}
	if disclosure != "" {
		if _, err := time.Parse("2006-01-02", disclosure); err != nil {
			return fmt.Errorf("%w: %s", errInvalidSecurityUpdate, serverCLIText("server_cli.security.invalid_disclosure_date"))
		}
	}
	if severity != "" {
		switch severity {
		case "critical", "high", "medium", "low", "informational":
		default:
			return fmt.Errorf("%w: %s", errInvalidSecurityUpdate, serverCLIText("server_cli.security.invalid_severity"))
		}
	}
	return nil
}

func securityUpdateExitCode(err error) int {
	if errors.Is(err, errInvalidSecurityUpdate) {
		return 65
	}
	return 1
}

func securityMaintenanceUsageError(action string, args []string) (string, string, bool) {
	usageByAction := map[string]string{
		"list":   serverCLITf("server_cli.security.usage_list", "binary", processBinaryName()),
		"show":   serverCLITf("server_cli.security.usage_show", "binary", processBinaryName()),
		"export": serverCLITf("server_cli.security.usage_export", "binary", processBinaryName()),
		"update": serverCLITf("server_cli.security.usage_update", "binary", processBinaryName()),
	}
	usage, known := usageByAction[action]
	if !known {
		if action == "" || action == "help" || action == "--help" {
			return "", "", false
		}
		return serverCLITf("server_cli.security.unknown_action", "action", action), serverCLITf("server_cli.security.usage_all", "binary", processBinaryName()), true
	}
	invalid := func(reason string) (string, string, bool) {
		return reason, usage, true
	}
	switch action {
	case "list":
		fs := flag.NewFlagSet("security list", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		status := fs.String("status", "", "filter by status")
		if err := fs.Parse(args); err != nil {
			return invalid(serverCLITf("server_cli.security.invalid_arguments", "error", err))
		}
		if fs.NArg() != 0 {
			return invalid(serverCLITf("server_cli.security.unexpected_argument", "argument", fs.Arg(0)))
		}
		if *status != "" {
			if _, ok := securityStatusOrder[*status]; !ok {
				return invalid(serverCLITf("server_cli.security.invalid_status_value", "status", *status))
			}
		}
	case "show":
		if len(args) != 1 {
			return invalid(serverCLIText("server_cli.security.show_id_required"))
		}
		if !validSecurityTrackingID(args[0]) {
			return invalid(serverCLIText("server_cli.security.invalid_tracking_id"))
		}
	case "export":
		if len(args) == 0 {
			return invalid(serverCLIText("server_cli.security.export_id_required"))
		}
		if !validSecurityTrackingID(args[0]) {
			return invalid(serverCLIText("server_cli.security.invalid_tracking_id"))
		}
		fs := flag.NewFlagSet("security export", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.String("output", "", "output path or - for stdout")
		if err := fs.Parse(args[1:]); err != nil {
			return invalid(serverCLITf("server_cli.security.invalid_arguments", "error", err))
		}
		if fs.NArg() != 0 {
			return invalid(serverCLITf("server_cli.security.unexpected_argument", "argument", fs.Arg(0)))
		}
	case "update":
		if len(args) == 0 {
			return invalid(serverCLIText("server_cli.security.update_id_required"))
		}
		if !validSecurityTrackingID(args[0]) {
			return invalid(serverCLIText("server_cli.security.invalid_tracking_id"))
		}
		fs := flag.NewFlagSet("security update", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		status := fs.String("status", "", "new status")
		comment := fs.String("comment", "", "researcher-visible comment")
		disclosure := fs.String("disclosure-date", "", "expected disclosure date")
		severity := fs.String("severity", "", "severity level")
		if err := fs.Parse(args[1:]); err != nil {
			return invalid(serverCLITf("server_cli.security.invalid_arguments", "error", err))
		}
		if fs.NArg() != 0 {
			return invalid(serverCLITf("server_cli.security.unexpected_argument", "argument", fs.Arg(0)))
		}
		if *status == "" && *comment == "" && *disclosure == "" && *severity == "" {
			return invalid(serverCLIText("server_cli.security.update_field_required"))
		}
	}
	return "", "", false
}

func runMaintenanceSecurity(action string, args []string) {
	if reason, usage, invalid := securityMaintenanceUsageError(action, args); invalid {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.command_error", "error", reason))
		fmt.Fprintln(os.Stderr, usage)
		exitFunc(2)
		return
	}
	if action == "help" || action == "--help" || action == "" {
		fmt.Println(serverCLIText("server_cli.security.help_heading"))
		fmt.Println(serverCLIText("server_cli.security.help_list"))
		fmt.Println(serverCLIText("server_cli.security.help_show"))
		fmt.Println(serverCLIText("server_cli.security.help_export"))
		fmt.Println(serverCLIText("server_cli.security.help_update"))
		return
	}
	cfg := pgpRequireAuthorized()
	if cfg == nil {
		return
	}
	dm, err := pgpOpenDB(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.database_open_failed", "error", err))
		exitFunc(1)
		return
	}
	defer closeutil.Close(dm)
	if err := pgpMigrateLegacyReports(cfg, dm); err != nil {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.report_migration_failed", "error", err))
		exitFunc(1)
		return
	}
	db := dm.ServerDB()
	table := database.ServerTableName(db, "security_reports")
	switch action {
	case "list":
		fs := flag.NewFlagSet("security list", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		statusFilter := fs.String("status", "", "filter by status")
		if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.usage_list", "binary", processBinaryName()))
			exitFunc(2)
			return
		}
		if *statusFilter != "" {
			if _, ok := securityStatusOrder[*statusFilter]; !ok {
				fmt.Fprintln(os.Stderr, serverCLIText("server_cli.security.invalid_status"))
				exitFunc(2)
				return
			}
		}
		query := fmt.Sprintf("SELECT tracking_id,status,severity,component,created_at,updated_at FROM %s", table)
		var rows *database.TimedRows
		if *statusFilter == "" {
			rows, err = db.Query(context.Background(), query+" ORDER BY created_at DESC")
		} else {
			rows, err = db.Query(context.Background(), query+" WHERE status = ? ORDER BY created_at DESC", *statusFilter)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.list_failed", "error", err))
			exitFunc(1)
			return
		}
		fmt.Println(serverCLIText("server_cli.security.list_header"))
		for rows.Next() {
			var id, status, severity, component, created, updated string
			if err := rows.Scan(&id, &status, &severity, &component, &created, &updated); err != nil {
				closeErr := rows.Close()
				fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.read_failed", "error", errors.Join(err, closeErr)))
				exitFunc(1)
				return
			}
			fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\n", id, status, severity, component, created, updated)
		}
		rowsErr := rows.Err()
		closeErr := rows.Close()
		if err := errors.Join(rowsErr, closeErr); err != nil {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.iterate_failed", "error", err))
			exitFunc(1)
		}
	case "show":
		if len(args) != 1 || !validSecurityTrackingID(args[0]) {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.usage_show", "binary", processBinaryName()))
			exitFunc(2)
			return
		}
		var id, status, severity, component, comment string
		var disclosure sql.NullString
		err = db.QueryRow(context.Background(), fmt.Sprintf("SELECT tracking_id,status,severity,component,researcher_comment,disclosure_date FROM %s WHERE tracking_id = ?", table), args[0]).Scan(&id, &status, &severity, &component, &comment, &disclosure)
		if err != nil {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.read_failed", "error", err))
			exitFunc(1)
			return
		}
		fmt.Println(serverCLITf("server_cli.security.show_fields", "id", id, "status", status, "severity", severity, "component", component, "comment", comment))
		if disclosure.Valid {
			fmt.Println(serverCLITf("server_cli.security.disclosure_date", "date", disclosure.String))
		}
	case "export":
		fs := flag.NewFlagSet("security export", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		output := fs.String("output", "", "output path or - for stdout")
		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.usage_export", "binary", processBinaryName()))
			exitFunc(2)
			return
		}
		id := args[0]
		if !validSecurityTrackingID(id) {
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.security.invalid_tracking_id"))
			exitFunc(2)
			return
		}
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.usage_export", "binary", processBinaryName()))
			exitFunc(2)
			return
		}
		var body []byte
		if err := db.QueryRow(context.Background(), fmt.Sprintf("SELECT body_enc FROM %s WHERE tracking_id = ?", table), id).Scan(&body); err != nil {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.read_encrypted_failed", "error", err))
			exitFunc(1)
			return
		}
		if *output == "-" {
			_, err = os.Stdout.Write(body)
		} else {
			path := *output
			if path == "" {
				path = id + ".asc"
			}
			file, openErr := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if openErr != nil {
				err = openErr
			} else {
				_, err = file.Write(body)
				err = errors.Join(err, file.Close())
				if err == nil {
					err = os.Chmod(path, 0o600)
				}
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.write_encrypted_failed", "error", err))
			exitFunc(1)
			return
		}
		configuredLogManager().Security().Log(logging.SecurityEntry{Timestamp: time.Now().UTC(), Event: logging.SecurityEventReportExported, IP: "-", Details: "tracking_id=" + id})
	case "update":
		fs := flag.NewFlagSet("security update", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		status := fs.String("status", "", "new status")
		comment := fs.String("comment", "", "researcher-visible comment")
		disclosure := fs.String("disclosure-date", "", "expected disclosure date")
		severity := fs.String("severity", "", "severity level")
		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.usage_update", "binary", processBinaryName()))
			exitFunc(2)
			return
		}
		id := args[0]
		if !validSecurityTrackingID(id) {
			fmt.Fprintln(os.Stderr, serverCLIText("server_cli.security.invalid_tracking_id"))
			exitFunc(2)
			return
		}
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 || (*status == "" && *comment == "" && *disclosure == "" && *severity == "") {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.usage_update", "binary", processBinaryName()))
			exitFunc(2)
			return
		}
		if err := validateSecurityUpdateFields(*status, *comment, *disclosure, *severity); err != nil {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.command_error", "error", err))
			exitFunc(65)
			return
		}
		oldStatus := ""
		var creditPref, creditName, reportSeverity string
		err = db.Write(context.Background(), func(tx database.Tx) error {
			if err := tx.QueryRow(fmt.Sprintf("SELECT status,credit_pref,credit_name,severity FROM %s WHERE tracking_id = ?", table), id).Scan(&oldStatus, &creditPref, &creditName, &reportSeverity); err != nil {
				return err
			}
			newStatus := oldStatus
			if *status != "" {
				if *status != "wont_fix" && securityStatusOrder[*status] < securityStatusOrder[oldStatus] {
					return fmt.Errorf("%w: %s", errInvalidSecurityUpdate, serverCLIText("server_cli.security.status_cannot_move_backward"))
				}
				newStatus = *status
			}
			if *severity != "" {
				reportSeverity = *severity
			}
			closedAt := ""
			if newStatus == "disclosed" || newStatus == "wont_fix" {
				closedAt = time.Now().UTC().Format(time.RFC3339)
			}
			_, err := tx.Exec(fmt.Sprintf("UPDATE %s SET status=?, researcher_comment=CASE WHEN ?='' THEN researcher_comment ELSE ? END, disclosure_date=CASE WHEN ?='' THEN disclosure_date ELSE ? END, severity=?, closed_at=CASE WHEN ?='' THEN closed_at ELSE ? END, updated_at=? WHERE tracking_id=?", table), newStatus, *comment, *comment, *disclosure, *disclosure, reportSeverity, closedAt, closedAt, time.Now().UTC().Format(time.RFC3339), id)
			if err != nil {
				return err
			}
			if newStatus == "disclosed" && oldStatus != "disclosed" && creditPref != "no" {
				credit := creditName
				if creditPref == "anon" {
					var count int
					if err := tx.QueryRow("SELECT COUNT(*) FROM " + database.ServerTableName(db, "security_thanks") + " WHERE credit LIKE 'Anonymous Researcher #%'").Scan(&count); err != nil {
						return err
					}
					credit = fmt.Sprintf("Anonymous Researcher #%d", count+1)
				}
				if credit == "" {
					return errors.New(serverCLIText("server_cli.security.disclosure_credit_missing"))
				}
				thanks := database.ServerTableName(db, "security_thanks")
				_, err = tx.Exec(fmt.Sprintf("INSERT INTO %s (tracking_id,credit,severity,disclosed_on) VALUES (?,?,?,?) ON CONFLICT(tracking_id) DO NOTHING", thanks), id, credit, reportSeverity, time.Now().UTC().Format("2006-01-02"))
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.update_failed", "error", err))
			exitFunc(securityUpdateExitCode(err))
			return
		}
		newStatus := oldStatus
		if *status != "" {
			newStatus = *status
		}
		configuredLogManager().Security().Log(logging.SecurityEntry{Timestamp: time.Now().UTC(), Event: logging.SecurityEventReportUpdated, IP: "-", Details: fmt.Sprintf("tracking_id=%s old_status=%s new_status=%s", id, oldStatus, newStatus)})
		if cfg.Server.Notifications.Email.Enabled {
			sendSecurityStatusNotice(cfg, db, table, id, *status)
		}
		fmt.Println(display.Emoji("✅", "[OK]") + " " + serverCLIText("server_cli.security.report_updated"))
	default:
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.usage_all", "binary", processBinaryName()))
		exitFunc(2)
	}
}

func validSecurityTrackingID(id string) bool {
	if len(id) != len(security.TrackingIDPrefix)+security.TrackingIDRandomHexChars || id[:len(security.TrackingIDPrefix)] != security.TrackingIDPrefix {
		return false
	}
	_, err := hex.DecodeString(id[len(security.TrackingIDPrefix):])
	return err == nil
}

func sendSecurityStatusNotice(cfg *config.ServerConfig, db *database.DB, table, id, newStatus string) {
	if newStatus == "" {
		return
	}
	var encrypted []byte
	var language string
	if err := db.QueryRow(context.Background(), fmt.Sprintf("SELECT contact_enc, researcher_language FROM %s WHERE tracking_id = ?", table), id).Scan(&encrypted, &language); err != nil || len(encrypted) == 0 {
		return
	}
	plain, err := security.DecryptAESGCM(cfg.Server.Security.EncryptionKey, string(encrypted))
	if err != nil {
		return
	}
	var contact struct {
		Email string `json:"email"`
	}
	if json.Unmarshal(plain, &contact) != nil || contact.Email == "" {
		return
	}
	mailer, configured, bootstrapErr := email.BootstrapMailer(cfg)
	if bootstrapErr != nil {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.status_notice_failed", "error", bootstrapErr))
		return
	}
	if !configured || mailer == nil {
		return
	}
	if err := mailer.SendSecurityReportStatusLocalized(contact.Email, id, newStatus, language); err != nil {
		fmt.Fprintln(os.Stderr, serverCLITf("server_cli.security.status_notice_failed", "error", err))
	}
}
