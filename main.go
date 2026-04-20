package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/go-chi/chi/middleware"
	"github.com/gorilla/sessions"
	"github.com/labstack/echo/v5"
	_ "modernc.org/sqlite"
)

type Post struct {
	ID          int
	Title       string
	Slug        string
	Content     string
	PublishedAt time.Time
}

type Template struct {
	templates *template.Template
}

func (t *Template) Render(c *echo.Context, w io.Writer, name string, data any) error {
	err := t.templates.ExecuteTemplate(w, name, data)
	if err != nil {
		log.Println(err)
	}
	return err
}

func NewSessionMiddleware(store sessions.Store) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			c.Set("_session_store", store)
			return next(c)
		}
	}
}

func GetSession(c *echo.Context, name string) (*sessions.Session, error) {
	store, err := echo.ContextGet[sessions.Store](c, "_session_store")
	if err != nil {
		return nil, fmt.Errorf("failed to get session store: %w", err)
	}
	return store.Get(c.Request(), name)
}

func readPosts(db *sql.DB) ([]Post, error) {
	query := `SELECT id, title, slug, content, published_at FROM posts ORDER BY published_at DESC;`
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var posts []Post
	for rows.Next() {
		var post Post
		err := rows.Scan(&post.ID, &post.Title, &post.Slug, &post.Content, &post.PublishedAt)
		if err != nil {
			return nil, err
		}
		posts = append(posts, post)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return posts, nil
}

func readPost(db *sql.DB, slug string) (Post, error) {
	query := `SELECT id, title, slug, content, published_at FROM posts WHERE slug = ?;`
	row := db.QueryRow(query, slug)
	var post Post
	err := row.Scan(&post.ID, &post.Title, &post.Slug, &post.Content, &post.PublishedAt)
	if err != nil {
		return Post{}, err
	}
	return post, nil
}

func createPost(db *sql.DB, post Post) error {
	query := `INSERT INTO posts (title, slug, content) VALUES (?, ?, ?);`
	res, err := db.Exec(query, post.Title, post.Slug, post.Content)
	if err != nil {
		return err
	}
	_, err = res.RowsAffected()
	if err != nil {
		return err
	}
	return nil
}

func updatePost(db *sql.DB, post Post, id int) error {
	query := `UPDATE posts SET title = ?, slug = ?, content = ? WHERE id = ?;`
	res, err := db.Exec(query, post.Title, post.Slug, post.Content, id)
	if err != nil {
		return err
	}
	_, err = res.RowsAffected()
	if err != nil {
		return err
	}
	return nil
}

func deletePost(db *sql.DB, id int) error {
	query := `DELETE FROM posts WHERE id = ?;`
	res, err := db.Exec(query, id)
	if err != nil {
		return err
	}
	_, err = res.RowsAffected()
	if err != nil {
		return err
	}
	return nil
}

func protected(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		_, err := GetSession(c, "session")
		if err != nil {
			return err
		}
		return next(c)
	}
}

func customHTTPErrorHandler(c *echo.Context, err error) {
	if resp, uErr := echo.UnwrapResponse(c.Response()); uErr == nil {
		if resp.Committed {
			return // response has been already sent to the client by handler or some middleware
		}
	}

	code := http.StatusInternalServerError
	var sc echo.HTTPStatusCoder
	if errors.As(err, &sc) { // find error in an error chain that implements HTTPStatusCoder
		if tmp := sc.StatusCode(); tmp != 0 {
			code = tmp
		}
	}
	log.Println("Error: ", err)
	var cErr error
	if c.Request().Method == http.MethodHead {
		cErr = c.NoContent(code)
	} else {
		errorPage := fmt.Sprintf("%d.html", code)
		cErr = c.File(errorPage)
	}
	if cErr != nil {
		c.Logger().Error("failed to send error page to client", "error", errors.Join(err, cErr))
	}
}

func main() {
	db, err := connectToDB()
	if err != nil {
		log.Fatalf("connectToDB: %v", err)
	}

	defer db.Close()
	err = makeMigrations(db)
	if err != nil {
		log.Fatalf("makeMigrations: %v", err)
	}

	e := echo.New()
	e.Use(middleware.RequestLogger())
	e.Renderer = &Template{
		templates: template.Must(template.ParseGlob("templates/*.html")),
	}
	e.HTTPErrorHandler = customHTTPErrorHandler
	sessionStore := sessions.NewCookieStore([]byte("secret"))
	e.Use(NewSessionMiddleware(sessionStore))
	e.GET("/", func(c *echo.Context) error {
		return c.Redirect(http.StatusMovedPermanently, "/posts")
	})

	admin := e.Group("/admin")
	admin.POST("/login", adminLogin)
	admin.GET("", adminGetPosts(db), protected)
	admin.GET("/add/form", adminAddPostForm, protected)
	admin.POST("/add", adminAddPost(db), protected)
	admin.GET("/edit/:slug", adminEditPostForm(db), protected)
	admin.PUT("/edit/:id", adminEditPost(db), protected)
	admin.DELETE("/delete/:id", adminDeletePost(db), protected)
	admin.GET("/login/form", adminLoginForm)

	posts := e.Group("/posts")
	posts.GET("", getPosts(db))
	posts.GET("/:slug", getPost(db))

	if err := e.Start(":1323"); err != nil {
		e.Logger.Error("failed to start server", "error", err)
	}
}

func connectToDB() (*sql.DB, error) {
	db, err := sql.Open("sqlite", "mypersonal_blog.db")
	if err != nil {
		return nil, err
	}

	log.Println("Successfully create sqlite database")
	return db, nil
}

func makeMigrations(db *sql.DB) error {
	query := `CREATE TABLE IF NOT EXISTS posts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title VARCHAR(60) NOT NULL UNIQUE,
		slug VARCHAR(255) NOT NULL UNIQUE,
		content TEXT,
		published_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
	);`
	if _, err := db.Exec(query); err != nil {
		return err
	}
	log.Println("Successfully new migrations")
	return nil
}

func getPosts(db *sql.DB) echo.HandlerFunc {
	return func(c *echo.Context) error {
		posts, err := readPosts(db)
		if err != nil {
			fmt.Println(err)
			return echo.NewHTTPError(http.StatusNotFound, "internal server error")
		}
		return c.Render(http.StatusOK, "index.html", map[string]any{
			"TitlePage": "Posts",
			"Posts":     posts,
		})
	}
}

func getPost(db *sql.DB) echo.HandlerFunc {
	return func(c *echo.Context) error {
		slug := c.Param("slug")
		post, err := readPost(db, slug)
		if err != nil {
			log.Println(err)
			if errors.Is(err, sql.ErrNoRows) {
				return echo.NewHTTPError(http.StatusNotFound, "post not found")
			}
			return echo.NewHTTPError(http.StatusInternalServerError, "internal server error")
		}

		log.Println(post)
		return c.Render(http.StatusOK, "post_detail.html", map[string]any{
			"TitlePage": "Post",
			"Post":      post,
		})
	}
}

func adminLoginForm(c *echo.Context) error {
	return c.Render(http.StatusOK, "login_admin.html", map[string]any{
		"TitlePage": "Register Ford Admin",
	})
}

func adminLogin(c *echo.Context) error {
	username := c.FormValue("username")
	password := c.FormValue("password")

	// Cek kredensial (contoh sederhana)
	if username == "admin" && password == "123" {
		sess, err := GetSession(c, "session")
		if err != nil {
			return err
		}
		sess.Options = &sessions.Options{
			Path:     "/",
			MaxAge:   86400 * 7, // 7 Hari (Ini yang membuat "tidak perlu login kembali")
			HttpOnly: true,
		}
		sess.Values["authenticated"] = true
		sess.Values["username"] = username
		if err := sess.Save(c.Request(), c.Response()); err != nil {
			return err
		}

		return c.Redirect(http.StatusMovedPermanently, "/admin")
	}
	return c.String(http.StatusUnauthorized, "Gagal Login")
}

func adminAddPostForm(c *echo.Context) error {
	return c.Render(http.StatusOK, "admin_add_post_form.html", map[string]any{
		"titlePage": "Add Post Form",
	})
}

func adminAddPost(db *sql.DB) echo.HandlerFunc {
	return func(c *echo.Context) error {
		title := c.FormValue("title")
		content := c.FormValue("content")
		slug := strings.ToLower(strings.Replace(title, " ", "-", -1))
		post := Post{
			Title:   title,
			Content: content,
			Slug:    slug,
		}
		log.Println(post.Slug)
		if err := createPost(db, post); err != nil {
			log.Printf("createPost: %v\n", err)
			return echo.NewHTTPError(http.StatusInternalServerError, "internal server error")
		}
		return c.Redirect(http.StatusMovedPermanently, "/admin")
	}
}

func adminEditPostForm(db *sql.DB) echo.HandlerFunc {
	return func(c *echo.Context) error {
		slug := c.Param("slug")
		post, err := readPost(db, slug)
		if err != nil {
			log.Println(err)
			if errors.Is(err, sql.ErrNoRows) {
				return echo.NewHTTPError(http.StatusNotFound, "post not found")
			}
			return echo.NewHTTPError(http.StatusInternalServerError, "internal server error")
		}

		log.Println(post)

		return c.Render(http.StatusOK, "admin_edit_post_form.html", map[string]any{
			"TitlePage": "Post",
			"Post":      post,
		})
	}
}

func adminEditPost(db *sql.DB) echo.HandlerFunc {
	return func(c *echo.Context) error {
		id, err := strconv.Atoi(c.Param("id"))
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid post id")
		}
		title := c.FormValue("title")
		content := c.FormValue("content")
		slug := strings.ToLower(strings.Replace(title, " ", "-", -1))
		post := Post{
			Title:   title,
			Content: content,
			Slug:    slug,
		}
		if err := updatePost(db, post, id); err != nil {
			log.Printf("updatePost: %v\n", err)
			return echo.NewHTTPError(http.StatusInternalServerError, "internal server error")
		}
		log.Println("Edit success")
		c.Response().Header().Set("HX-Redirect", "/admin")
		return c.NoContent(http.StatusOK)
	}
}

func adminGetPosts(db *sql.DB) echo.HandlerFunc {
	return func(c *echo.Context) error {
		posts, err := readPosts(db)
		if err != nil {
			fmt.Println(err)
			return echo.NewHTTPError(http.StatusNotFound, "internal server error")
		}
		return c.Render(http.StatusOK, "admin_posts.html", map[string]any{
			"TitlePage": "Posts",
			"Posts":     posts,
		})
	}
}

func adminDeletePost(db *sql.DB) echo.HandlerFunc {
	return func(c *echo.Context) error {
		id, err := strconv.Atoi(c.Param("id"))
		log.Println(id)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid post id")
		}
		if err := deletePost(db, id); err != nil {
			log.Printf("deletePost: %v\n", err)
			return echo.NewHTTPError(http.StatusInternalServerError, "internal server error")
		}
		c.Response().Header().Set("HX-Redirect", "/admin")
		return c.NoContent(http.StatusOK)
	}
}
