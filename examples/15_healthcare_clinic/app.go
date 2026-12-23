package main

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/i18n"
	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── Domain Entities (with PostgreSQL RLS Contract) ───────────────────────── */

type Patient struct {
	orm.Model
	ClinicID       int64  `orm:"notNull,index" json:"clinic_id"`
	Name           string `orm:"notNull" json:"name"`
	EncryptedNotes string `orm:"notNull" json:"encrypted_notes"`
}

func (Patient) TableName() string { return "patients" }

// RLSPolicies implements orm.RLSProvider so DataContract & PostgreSQL DDL enforce
// strict row-level clinic tenant isolation at the database layer.
func (Patient) RLSPolicies() []orm.RLSPolicy {
	return []orm.RLSPolicy{
		{
			Name:      "patients_clinic_isolation",
			Command:   orm.RLSAll,
			Using:     "clinic_id = current_setting('app.clinic_id')::bigint",
			WithCheck: "clinic_id = current_setting('app.clinic_id')::bigint",
		},
	}
}

type Appointment struct {
	orm.Model
	ClinicID  int64    `orm:"notNull,index" json:"clinic_id"`
	PatientID int64    `orm:"notNull,index,fk:patients(id),onDelete:CASCADE" json:"patient_id"`
	Reason    string   `orm:"notNull" json:"reason"`
	Status    string   `orm:"notNull,default:'scheduled'" json:"status"`
	Patient   *Patient `orm:"belongsTo,foreignKey:patient_id" json:"patient,omitempty"`
}

func (Appointment) TableName() string { return "appointments" }

/* ───────────────────────── App Config & Bootstrap ───────────────────────── */

type AppConfig struct {
	SQLiteDSN    string
	JWTSecret    string
	CipherSecret string
	LabUser      string
	LabPass      string
}

type WillowCareApp struct {
	App          *forest.App
	Engine       *orm.Engine
	SQLDB        *sql.DB
	JWTSvc       *auth.JWT
	NotesCipher  *auth.Cipher
	Patients     *orm.Repository[Patient]
	Appointments *orm.Repository[Appointment]
	Models       []any
}

func NewWillowCareApp(ctx context.Context, cfg AppConfig) (*WillowCareApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:willowcare?mode=memory&cache=shared"
	}
	if cfg.JWTSecret == "" {
		cfg.JWTSecret = "willowcare-clinician-jwt-secret-32b!"
	}
	if cfg.CipherSecret == "" {
		cfg.CipherSecret = "willowcare-phi-aes256-gcm-key-32b!"
	}
	if cfg.LabUser == "" {
		cfg.LabUser = "legacy_lab"
	}
	if cfg.LabPass == "" {
		cfg.LabPass = "LabSecret!2026"
	}

	sqlDB, err := sql.Open("sqlite", cfg.SQLiteDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("enable foreign_keys: %w", err)
	}

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{}).Use(
		orm.LintMiddleware(orm.LintConfig{
			DisallowUnboundedSelect: true,
			DisallowUnscopedWrite:   true,
			DisallowSelectStar:      true,
			Strict:                  true,
		}),
		orm.BudgetMiddleware(orm.BudgetConfig{
			MaxQueriesPerContext: 20,
			MaxDuration:          500 * time.Millisecond,
			Strict:               true,
		}),
	)

	models := []any{Patient{}, Appointment{}}
	if err := engine.AutoMigrate(ctx, models...); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	report, err := engine.VerifyModels(ctx, models...)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("verify models: %w", err)
	}
	if err := report.Err(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	jwtSvc, err := auth.NewJWT(auth.JWTConfig{
		Secret: cfg.JWTSecret,
		Issuer: "willowcare",
		TTL:    time.Hour,
	})
	if err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	notesCipher, err := auth.NewCipherFromSecret(cfg.CipherSecret)
	if err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	bundle := i18n.NewBundle("en").
		AddLocale("en", map[string]any{
			"appointment": map[string]any{
				"notice": "Hello {patient}, your appointment for {reason} is {status}.",
			},
		}).
		AddLocale("es", map[string]any{
			"appointment": map[string]any{
				"notice": "Hola {patient}, su cita para {reason} está {status}.",
			},
		})

	patientRepo := orm.NewRepository[Patient](engine)
	apptRepo := orm.NewRepository[Appointment](engine)

	labGuard := auth.BasicAuthGuard(func(_ *forest.Ctx, username, password string) (*auth.Principal, bool) {
		if auth.ConstantTimeEqual(username, cfg.LabUser) && auth.ConstantTimeEqual(password, cfg.LabPass) {
			return &auth.Principal{
				Subject: username,
				Roles:   []string{"lab"},
			}, true
		}
		return nil, false
	})

	clinicMod := forest.NewModule("clinic").Controllers(&ClinicController{
		patients:     patientRepo,
		appointments: apptRepo,
		cipher:       notesCipher,
		jwtGuard:     auth.JWTGuard(jwtSvc),
		labGuard:     labGuard,
	})

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		i18n.Module(bundle),
		clinicMod,
	},
		forest.WithName("WillowCare"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "WillowCare Multi-Tenant Clinic API",
			Version:     "1.0.0",
			Description: "HIPAA-minded multi-tenant clinic API with RLS Data Contracts, PHI encryption, and bilingual notices",
		}),
	)

	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
		bundle.Middleware(),
		func(next forest.HandlerFunc) forest.HandlerFunc {
			return func(c *forest.Ctx) error {
				bCtx, _ := orm.WithQueryBudget(c.Context())
				c.WithContext(bCtx)
				return next(c)
			}
		},
	)

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &WillowCareApp{
		App:          app,
		Engine:       engine,
		SQLDB:        sqlDB,
		JWTSvc:       jwtSvc,
		NotesCipher:  notesCipher,
		Patients:     patientRepo,
		Appointments: apptRepo,
		Models:       models,
	}, nil
}

func (w *WillowCareApp) Close(ctx context.Context) error {
	_ = w.App.Close(ctx)
	return w.SQLDB.Close()
}

/* ───────────────────────── Clinic & Legacy Lab Controller ───────────────────────── */

type CreatePatientReq struct {
	Name  string `json:"name" validate:"required,min=2"`
	Notes string `json:"notes" validate:"required,min=2"`
}

type CreateAppointmentReq struct {
	PatientID int64  `json:"patient_id" validate:"required,gt=0"`
	Reason    string `json:"reason" validate:"required,min=2"`
	Status    string `json:"status" validate:"omitempty,oneof=scheduled confirmed completed cancelled"`
}

type ClinicController struct {
	patients     *orm.Repository[Patient]
	appointments *orm.Repository[Appointment]
	cipher       *auth.Cipher
	jwtGuard     forest.Guard
	labGuard     forest.Guard
}

func (cc *ClinicController) Prefix() string { return "" }

func clinicIDFromPrincipal(p *auth.Principal) (int64, error) {
	if p == nil || p.Meta == nil {
		return 0, forest.Forbidden("missing clinic_id claim")
	}
	switch v := p.Meta["clinic_id"].(type) {
	case float64:
		if v > 0 {
			return int64(v), nil
		}
	case int64:
		if v > 0 {
			return v, nil
		}
	case int:
		if v > 0 {
			return int64(v), nil
		}
	}
	return 0, forest.Forbidden("invalid clinic_id claim")
}

func (cc *ClinicController) Routes(r *forest.Router) {
	// Clinician JWT endpoint: create patient with AES-256-GCM encrypted medical notes
	r.POST("/patients", forest.Handle(func(c *forest.Ctx, req CreatePatientReq) (map[string]any, error) {
		p, _ := auth.PrincipalFromCtx(c)
		clinicID, err := clinicIDFromPrincipal(p)
		if err != nil {
			return nil, err
		}
		aad := []byte(fmt.Sprintf("clinic:%d", clinicID))
		encNotes, err := cc.cipher.EncryptString(req.Notes, aad)
		if err != nil {
			return nil, err
		}
		pat := &Patient{
			ClinicID:       clinicID,
			Name:           req.Name,
			EncryptedNotes: encNotes,
		}
		if err := cc.patients.Create(c.Context(), pat); err != nil {
			return nil, err
		}
		return map[string]any{
			"id":        pat.ID,
			"clinic_id": pat.ClinicID,
			"name":      pat.Name,
			"notes":     req.Notes,
		}, nil
	})).Guards(cc.jwtGuard, auth.RolesGuard("clinician")).Summary("Create encrypted patient record").Tags("Patients")

	// Clinician JWT endpoint: read patient scoped to clinician's clinic_id with decrypted notes
	r.GET("/patients/:id", func(c *forest.Ctx) error {
		p, _ := auth.PrincipalFromCtx(c)
		clinicID, err := clinicIDFromPrincipal(p)
		if err != nil {
			return err
		}
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		pat, err := cc.patients.Query().
			WhereEq("id", int64(id)).
			WhereEq("clinic_id", clinicID).
			First(c.Context())
		if err != nil {
			return forest.NotFound("patient not found in clinic")
		}
		aad := []byte(fmt.Sprintf("clinic:%d", pat.ClinicID))
		notes, err := cc.cipher.DecryptString(pat.EncryptedNotes, aad)
		if err != nil {
			return forest.InternalServerError("failed to decrypt clinical notes")
		}
		return c.OK(map[string]any{
			"id":        pat.ID,
			"clinic_id": pat.ClinicID,
			"name":      pat.Name,
			"notes":     notes,
		})
	}).Guards(cc.jwtGuard, auth.RolesGuard("clinician")).Summary("Get decrypted patient record for clinic").Tags("Patients")

	// Clinician JWT endpoint: create appointment
	r.POST("/appointments", forest.Handle(func(c *forest.Ctx, req CreateAppointmentReq) (*Appointment, error) {
		p, _ := auth.PrincipalFromCtx(c)
		clinicID, err := clinicIDFromPrincipal(p)
		if err != nil {
			return nil, err
		}
		// Ensure patient belongs to clinician's clinic
		if _, err := cc.patients.Query().
			WhereEq("id", req.PatientID).
			WhereEq("clinic_id", clinicID).
			First(c.Context()); err != nil {
			return nil, forest.NotFound("patient not found in clinic")
		}
		status := req.Status
		if status == "" {
			status = "scheduled"
		}
		appt := &Appointment{
			ClinicID:  clinicID,
			PatientID: req.PatientID,
			Reason:    req.Reason,
			Status:    status,
		}
		if err := cc.appointments.Create(c.Context(), appt); err != nil {
			return nil, err
		}
		return appt, nil
	})).Guards(cc.jwtGuard, auth.RolesGuard("clinician")).Summary("Schedule patient appointment").Tags("Appointments")

	// Bilingual EN/ES appointment notice via i18n
	r.GET("/appointments/:id/notice", func(c *forest.Ctx) error {
		p, _ := auth.PrincipalFromCtx(c)
		clinicID, err := clinicIDFromPrincipal(p)
		if err != nil {
			return err
		}
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		appt, err := cc.appointments.Query().
			WhereEq("id", int64(id)).
			WhereEq("clinic_id", clinicID).
			Preload("Patient").
			First(c.Context())
		if err != nil {
			return forest.NotFound("appointment not found")
		}
		patientName := ""
		if appt.Patient != nil {
			patientName = appt.Patient.Name
		}
		notice := i18n.T(c, "appointment.notice", map[string]any{
			"patient": patientName,
			"reason":  appt.Reason,
			"status":  appt.Status,
		})
		return c.OK(map[string]any{
			"appointment_id": appt.ID,
			"locale":         i18n.Locale(c),
			"notice":         notice,
		})
	}).Guards(cc.jwtGuard, auth.RolesGuard("clinician")).Summary("Get localized EN/ES appointment notice").Tags("Appointments")

	// Legacy Lab integration endpoint protected by HTTP BasicAuthGuard
	r.GET("/lab/patients/:id/summary", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		pat, err := cc.patients.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("patient not found")
		}
		appts, err := cc.appointments.Query().
			WhereEq("patient_id", pat.ID).
			OrderBy("id", orm.Desc).
			Limit(10).
			All(c.Context())
		if err != nil {
			return err
		}
		p, _ := auth.PrincipalFromCtx(c)
		return c.OK(map[string]any{
			"lab_client":        p.Subject,
			"patient_id":        pat.ID,
			"clinic_id":         pat.ClinicID,
			"patient_name":      pat.Name,
			"appointment_count": len(appts),
		})
	}).Guards(cc.labGuard).Summary("Legacy lab integration patient summary (BasicAuth)").Tags("Lab")
}
