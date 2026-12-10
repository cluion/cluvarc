// Command db answers the database scenario with Gin and database/sql, as Gin has no database layer of its own.
package main

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
	"github.com/cluion/cluvarc/benchmarks/compare/scenario/sqldb"
)

type createUser struct {
	Name  string `json:"name" binding:"required"`
	Email string `json:"email" binding:"required,email"`
}

func main() { scenario.Serve(handler) }

func handler() (http.Handler, error) {
	db, err := sqldb.Open()
	if err != nil {
		return nil, err
	}
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	api := r.Group("/api/db")
	api.GET("/users/:id", func(c *gin.Context) {
		id, err := strconv.ParseInt(c.Param("id"), 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
			return
		}
		var u scenario.User
		err = db.QueryRowContext(c.Request.Context(), "SELECT id, name, email FROM bench_users WHERE id = $1", id).Scan(&u.ID, &u.Name, &u.Email)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		case err != nil:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		default:
			c.JSON(http.StatusOK, u)
		}
	})
	api.POST("/users", func(c *gin.Context) {
		var in createUser
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid"})
			return
		}
		u := scenario.User{Name: in.Name, Email: in.Email}
		if err := db.QueryRowContext(c.Request.Context(), "INSERT INTO bench_users (name, email) VALUES ($1, $2) RETURNING id", u.Name, u.Email).Scan(&u.ID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
			return
		}
		c.JSON(http.StatusCreated, u)
	})
	return r, nil
}
