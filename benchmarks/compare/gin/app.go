// Command gin answers the scenario with Gin, using its binding tags for validation.
// Unlike the others, Gin's ShouldBindJSON does not check the content type or reject unknown fields by default.
package main

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
)

type createUser struct {
	Name  string `json:"name" binding:"required"`
	Email string `json:"email" binding:"required,email"`
}

// handler uses Gin's recovery middleware and leaves out its request logger, as the other frameworks log nothing here.
func handler() (http.Handler, error) {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	api := r.Group("/api")
	api.GET("/users/:id", func(c *gin.Context) {
		id, err := strconv.ParseInt(c.Param("id"), 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
			return
		}
		c.JSON(http.StatusOK, scenario.User{ID: id, Name: "Ada", Email: "ada@example.com"})
	})
	api.POST("/users", func(c *gin.Context) {
		var in createUser
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid"})
			return
		}
		c.JSON(http.StatusCreated, scenario.User{ID: 1, Name: in.Name, Email: in.Email})
	})
	return r, nil
}
