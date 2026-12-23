package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type LMSUser struct {
	orm.Model
	Email        string `orm:"unique,notNull,index" json:"email"`
	Name         string `orm:"notNull" json:"name"`
	PasswordHash string `orm:"notNull" json:"password_hash" serialize:"-"`
	Role         string `orm:"notNull" json:"role"` // instructor | student
}

func (LMSUser) TableName() string { return "lms_users" }

func (u LMSUser) ToPrincipal() *auth.Principal {
	return &auth.Principal{
		Subject: u.Email,
		Roles:   []string{u.Role},
		Meta: map[string]any{
			"user_id": u.ID,
			"name":    u.Name,
		},
	}
}

type Course struct {
	orm.Model
	Title        string   `orm:"notNull" json:"title"`
	Description  string   `orm:"notNull,default:''" json:"description"`
	InstructorID int64    `orm:"notNull,index,fk:lms_users(id),onDelete:CASCADE" json:"instructor_id"`
	PassingScore int      `orm:"notNull,default:70" json:"passing_score"`
	QuizAnswers  []string `orm:"json" json:"quiz_answers,omitempty"`
	Lessons      []Lesson `orm:"hasMany,foreignKey:course_id" json:"lessons,omitempty"`
}

func (Course) TableName() string { return "courses" }

type Lesson struct {
	orm.Model
	CourseID int64   `orm:"notNull,index,fk:courses(id),onDelete:CASCADE" json:"course_id"`
	Title    string  `orm:"notNull" json:"title"`
	Content  string  `orm:"notNull" json:"content"`
	OrderIdx int     `orm:"notNull,default:0" json:"order_idx"`
	Course   *Course `orm:"belongsTo,foreignKey:course_id" json:"course,omitempty"`
}

func (Lesson) TableName() string { return "lessons" }

type Enrollment struct {
	orm.Model
	CourseID     int64   `orm:"notNull,index,fk:courses(id),onDelete:CASCADE" json:"course_id"`
	StudentEmail string  `orm:"notNull,index" json:"student_email"`
	Score        int     `orm:"notNull,default:0" json:"score"`
	Completed    bool    `orm:"notNull,default:false" json:"completed"`
	Course       *Course `orm:"belongsTo,foreignKey:course_id" json:"course,omitempty"`
}

func (Enrollment) TableName() string { return "enrollments" }

/* ───────────────────────── App Config & Bootstrap ───────────────────────── */

type AppConfig struct {
	SQLiteDSN     string
	SessionSecret string
}

type AlderLearnApp struct {
	App         *forest.App
	Engine      *orm.Engine
	SQLDB       *sql.DB
	Sessions    *auth.SessionManager
	Users       *orm.Repository[LMSUser]
	Courses     *orm.Repository[Course]
	Lessons     *orm.Repository[Lesson]
	Enrollments *orm.Repository[Enrollment]
}

func NewAlderLearnApp(ctx context.Context, cfg AppConfig) (*AlderLearnApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:alderlearn?mode=memory&cache=shared"
	}
	if cfg.SessionSecret == "" {
		cfg.SessionSecret = "alderlearn-encrypted-session-key-32b!"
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

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{})
	models := []any{LMSUser{}, Course{}, Lesson{}, Enrollment{}}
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

	sessions, err := auth.NewSessionManager(auth.SessionConfig{
		CookieName: "alderlearn_sid",
		Secret:     cfg.SessionSecret,
		TTL:        24 * time.Hour,
		Secure:     false, // HTTP allowed for local E2E testing
		SameSite:   http.SameSiteLaxMode,
	})
	if err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	userRepo := orm.NewRepository[LMSUser](engine)
	courseRepo := orm.NewRepository[Course](engine)
	lessonRepo := orm.NewRepository[Lesson](engine)
	enrollRepo := orm.NewRepository[Enrollment](engine)

	localStrat := auth.NewLocalStrategy(auth.LocalStrategyConfig{
		Validate: func(c *forest.Ctx, username, password string) (any, error) {
			u, err := userRepo.Query().WhereEq("email", strings.ToLower(strings.TrimSpace(username))).First(c.Context())
			if err != nil {
				return nil, fmt.Errorf("invalid credentials")
			}
			if !auth.VerifyPassword(password, u.PasswordHash) {
				return nil, fmt.Errorf("invalid credentials")
			}
			return *u, nil
		},
	})

	sessionStrat := auth.NewSessionStrategy(sessions, func(c *forest.Ctx, p *auth.Principal) (any, error) {
		u, err := userRepo.Query().WhereEq("email", strings.ToLower(p.Subject)).First(c.Context())
		if err != nil {
			return nil, fmt.Errorf("session user not found")
		}
		return *u, nil
	})

	authMod := forest.NewModule("lms_auth").Controllers(&LMSAuthController{
		users:    userRepo,
		sessions: sessions,
	})
	lmsMod := forest.NewModule("lms_courses").Controllers(&LMSCourseController{
		courses:     courseRepo,
		lessons:     lessonRepo,
		enrollments: enrollRepo,
	})

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		auth.PassportModule(localStrat, sessionStrat),
		authMod,
		lmsMod,
	},
		forest.WithName("AlderLearn"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "AlderLearn LMS API",
			Version:     "1.0.0",
			Description: "Online Learning Management System with Passport encrypted cookie sessions & RBAC",
		}),
	)

	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
	)
	app.UsePipes(forest.TrimStringsPipe())

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &AlderLearnApp{
		App:         app,
		Engine:      engine,
		SQLDB:       sqlDB,
		Sessions:    sessions,
		Users:       userRepo,
		Courses:     courseRepo,
		Lessons:     lessonRepo,
		Enrollments: enrollRepo,
	}, nil
}

func (a *AlderLearnApp) Close(ctx context.Context) error {
	_ = a.App.Close(ctx)
	return a.SQLDB.Close()
}

/* ───────────────────────── Auth Controller (Local + Encrypted Cookie Session) ───────────────────────── */

type RegisterLMSReq struct {
	Email    string `json:"email" validate:"required,email"`
	Name     string `json:"name" validate:"required,min=2"`
	Password string `json:"password" validate:"required,min=6"`
	Role     string `json:"role" validate:"required,oneof=instructor student"`
}

type LMSAuthController struct {
	users    *orm.Repository[LMSUser]
	sessions *auth.SessionManager
}

func (ac *LMSAuthController) Prefix() string { return "/auth" }

func (ac *LMSAuthController) Routes(r *forest.Router) {
	r.POST("/register", forest.Handle(func(c *forest.Ctx, req RegisterLMSReq) (map[string]any, error) {
		hash, err := auth.HashPassword(req.Password)
		if err != nil {
			return nil, err
		}
		u := LMSUser{
			Email:        strings.ToLower(req.Email),
			Name:         req.Name,
			PasswordHash: hash,
			Role:         req.Role,
		}
		if err := ac.users.Create(c.Context(), &u); err != nil {
			return nil, forest.Conflict("user already exists: %v", err)
		}
		return map[string]any{"user": forest.Serialize(u)}, nil
	})).Summary("Register instructor or student account").Tags("Auth")

	r.POST("/login", func(c *forest.Ctx) error {
		u, ok := auth.User[LMSUser](c)
		if !ok {
			return forest.Unauthorized("login failed")
		}
		if err := ac.sessions.Set(c, *u.ToPrincipal()); err != nil {
			return err
		}
		return c.OK(map[string]any{
			"logged_in": true,
			"user":      forest.Serialize(u),
		})
	}).Guards(auth.AuthGuard("local")).Summary("Login via LocalStrategy and issue encrypted HttpOnly session cookie").Tags("Auth")

	r.POST("/logout", func(c *forest.Ctx) error {
		ac.sessions.Clear(c)
		return c.OK(map[string]any{"logged_out": true})
	}).Summary("Clear encrypted session cookie").Tags("Auth")

	r.GET("/me", func(c *forest.Ctx) error {
		u, _ := auth.User[LMSUser](c)
		return c.OK(map[string]any{
			"user":     forest.Serialize(u),
			"strategy": auth.AuthStrategyName(c),
		})
	}).Guards(auth.AuthGuard("session"), auth.RolesGuard("instructor", "student")).Summary("Get current session user").Tags("Auth")
}

/* ───────────────────────── Courses, Lessons, Enrollments, Quiz & Certificates ───────────────────────── */

type CreateCourseReq struct {
	Title        string   `json:"title" validate:"required,min=3"`
	Description  string   `json:"description"`
	PassingScore int      `json:"passing_score" validate:"omitempty,gte=1,lte=100"`
	QuizAnswers  []string `json:"quiz_answers" validate:"required,min=1"`
}

type CreateLessonReq struct {
	Title    string `json:"title" validate:"required,min=2"`
	Content  string `json:"content" validate:"required,min=3"`
	OrderIdx int    `json:"order_idx" validate:"gte=0"`
}

type SubmitQuizReq struct {
	Answers []string `json:"answers" validate:"required,min=1"`
}

type LMSCourseController struct {
	courses     *orm.Repository[Course]
	lessons     *orm.Repository[Lesson]
	enrollments *orm.Repository[Enrollment]
}

func (cc *LMSCourseController) Prefix() string { return "/courses" }

func (cc *LMSCourseController) Routes(r *forest.Router) {
	// Instructor-only course creation (student receives 403 Forbidden!)
	r.POST("", forest.Handle(func(c *forest.Ctx, req CreateCourseReq) (*Course, error) {
		u, _ := auth.User[LMSUser](c)
		passing := req.PassingScore
		if passing == 0 {
			passing = 70
		}
		course := &Course{
			Title:        req.Title,
			Description:  req.Description,
			InstructorID: u.ID,
			PassingScore: passing,
			QuizAnswers:  req.QuizAnswers,
		}
		if err := cc.courses.Create(c.Context(), course); err != nil {
			return nil, err
		}
		return course, nil
	})).Guards(auth.AuthGuard("session"), auth.RolesGuard("instructor")).Summary("Create course (instructor only)").Tags("Courses")

	// Instructor-only lesson creation
	r.POST("/:id/lessons", forest.Handle(func(c *forest.Ctx, req CreateLessonReq) (*Lesson, error) {
		courseID, err := c.ParamInt("id")
		if err != nil {
			return nil, err
		}
		if _, err := cc.courses.FindByID(c.Context(), int64(courseID)); err != nil {
			return nil, forest.NotFound("course not found")
		}
		lesson := &Lesson{
			CourseID: int64(courseID),
			Title:    req.Title,
			Content:  req.Content,
			OrderIdx: req.OrderIdx,
		}
		if err := cc.lessons.Create(c.Context(), lesson); err != nil {
			return nil, err
		}
		return lesson, nil
	})).Guards(auth.AuthGuard("session"), auth.RolesGuard("instructor")).Summary("Add lesson to course").Tags("Courses")

	// View course with preloaded lessons (both instructor and student)
	r.GET("/:id", func(c *forest.Ctx) error {
		courseID, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		course, err := cc.courses.Query().
			WhereEq("id", int64(courseID)).
			Preload("Lessons").
			First(c.Context())
		if err != nil {
			return forest.NotFound("course not found")
		}
		sort.Slice(course.Lessons, func(i, j int) bool {
			return course.Lessons[i].OrderIdx < course.Lessons[j].OrderIdx
		})
		return c.OK(course)
	}).Guards(auth.AuthGuard("session"), auth.RolesGuard("instructor", "student")).Summary("Get course with preloaded lessons").Tags("Courses")

	// Enroll student in course
	r.POST("/:id/enroll", func(c *forest.Ctx) error {
		courseID, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		if _, err := cc.courses.FindByID(c.Context(), int64(courseID)); err != nil {
			return forest.NotFound("course not found")
		}
		u, _ := auth.User[LMSUser](c)
		existing, err := cc.enrollments.Query().
			WhereEq("course_id", int64(courseID)).
			WhereEq("student_email", u.Email).
			First(c.Context())
		if err == nil && existing != nil {
			return forest.Conflict("already enrolled")
		}
		enr := &Enrollment{
			CourseID:     int64(courseID),
			StudentEmail: u.Email,
			Score:        0,
			Completed:    false,
		}
		if err := cc.enrollments.Create(c.Context(), enr); err != nil {
			return err
		}
		// Demonstrate nested Preload("Course.Lessons")
		hydrated, err := cc.enrollments.Query().
			WhereEq("id", enr.ID).
			Preload("Course.Lessons").
			First(c.Context())
		if err != nil {
			return c.Created(enr)
		}
		return c.Created(hydrated)
	}).Guards(auth.AuthGuard("session"), auth.RolesGuard("instructor", "student")).Summary("Enroll in course").Tags("Enrollments")

	// Submit quiz & grade answers
	r.POST("/:id/quiz", forest.Handle(func(c *forest.Ctx, req SubmitQuizReq) (*Enrollment, error) {
		courseID, err := c.ParamInt("id")
		if err != nil {
			return nil, err
		}
		course, err := cc.courses.FindByID(c.Context(), int64(courseID))
		if err != nil {
			return nil, forest.NotFound("course not found")
		}
		u, _ := auth.User[LMSUser](c)
		enr, err := cc.enrollments.Query().
			WhereEq("course_id", course.ID).
			WhereEq("student_email", u.Email).
			First(c.Context())
		if err != nil {
			return nil, forest.Forbidden("must be enrolled to submit quiz")
		}

		correct := 0
		for i, expected := range course.QuizAnswers {
			if i < len(req.Answers) && strings.EqualFold(strings.TrimSpace(req.Answers[i]), strings.TrimSpace(expected)) {
				correct++
			}
		}
		score := 0
		if len(course.QuizAnswers) > 0 {
			score = (correct * 100) / len(course.QuizAnswers)
		}
		enr.Score = score
		enr.Completed = score >= course.PassingScore
		if err := cc.enrollments.Update(c.Context(), enr); err != nil {
			return nil, err
		}
		return enr, nil
	})).Guards(auth.AuthGuard("session"), auth.RolesGuard("instructor", "student")).Summary("Submit quiz answers for grading").Tags("Enrollments")

	// Download completion certificate as StreamableFile
	r.GET("/:id/certificate", func(c *forest.Ctx) error {
		courseID, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		course, err := cc.courses.FindByID(c.Context(), int64(courseID))
		if err != nil {
			return forest.NotFound("course not found")
		}
		u, _ := auth.User[LMSUser](c)
		enr, err := cc.enrollments.Query().
			WhereEq("course_id", course.ID).
			WhereEq("student_email", u.Email).
			First(c.Context())
		if err != nil {
			return forest.Forbidden("not enrolled in this course")
		}
		if !enr.Completed {
			return forest.Forbidden("course not yet completed (score %d < passing %d)", enr.Score, course.PassingScore)
		}

		cert := fmt.Sprintf(
			"=== ALDERLEARN CERTIFICATE OF COMPLETION ===\nStudent: %s (%s)\nCourse:  %s\nScore:   %d%%\nStatus:  COMPLETED\n",
			u.Name, u.Email, course.Title, enr.Score,
		)
		return c.SendStream(forest.NewStreamableBytes(
			[]byte(cert),
			forest.WithStreamType("text/plain; charset=utf-8"),
			forest.WithStreamFilename(fmt.Sprintf("certificate-course-%d.txt", course.ID)),
		))
	}).Guards(auth.AuthGuard("session"), auth.RolesGuard("instructor", "student")).Summary("Download completion certificate").Tags("Enrollments")
}
