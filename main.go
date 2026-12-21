package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/joho/godotenv"
	"github.com/laurentiu-m/chirpy/internal/auth"
	"github.com/laurentiu-m/chirpy/internal/database"
	_ "github.com/lib/pq"
)

type apiConfig struct {
	fileserverHits atomic.Int32
	db             *database.Queries
	platform       string
	jwtSecret      string
	polkaKey       string
}

func (cfg *apiConfig) middlewareMetricsInc(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg.fileserverHits.Add(1)
		next.ServeHTTP(w, r)
	})
}

func respondWithJSON(w http.ResponseWriter, code int, payload interface{}) {
	dat, err := json.Marshal(payload)
	if err != nil {
		log.Printf("Error marshalling JSON: %s", err)
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	w.Write(dat)
}

func respondWithError(w http.ResponseWriter, code int, msg string) {
	type errorResponse struct {
		Error string `json:"error"`
	}
	respondWithJSON(w, code, errorResponse{
		Error: msg,
	})
}

func main() {
	godotenv.Load()

	dbURL := os.Getenv("DB_URL")
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		log.Fatal(err)
	}

	dbQueries := database.New(db)

	platform := os.Getenv("PLATFORM")
	jwtSecret := os.Getenv("SECRET")
	polkaKey := os.Getenv("POLKA_KEY")
	if polkaKey == "" {
		log.Fatal("POLKA_KEY must be set")
	}

	apiCfg := apiConfig{
		db:        dbQueries,
		platform:  platform,
		jwtSecret: jwtSecret,
		polkaKey:  polkaKey,
	}

	mux := http.NewServeMux()

	directory := http.Dir(".")

	fileServerHandler := http.FileServer(directory)
	handler := http.StripPrefix("/app", fileServerHandler)

	mux.Handle("/app/", apiCfg.middlewareMetricsInc(handler))

	mux.HandleFunc("GET /api/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK\n"))
	})

	mux.HandleFunc("GET /admin/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		html := fmt.Sprintf(`<html>
			<body>
				<h1>Welcome, Chirpy Admin</h1>
				<p>Chirpy has been visited %d times!</p>
			</body>
			</html>`, apiCfg.fileserverHits.Load())

		w.Write([]byte(html))

	})

	mux.HandleFunc("POST /admin/reset", func(w http.ResponseWriter, r *http.Request) {
		if apiCfg.platform != "dev" {
			respondWithError(w, http.StatusForbidden, "403 Forbidden")
			return
		}

		ctx := r.Context()

		err := apiCfg.db.DeleteUsers(ctx)
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "500 Internal Server Error")
			return
		}

		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		apiCfg.fileserverHits.Store(0)
	})

	mux.HandleFunc("POST /api/users", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		type parameters struct {
			Password string `json:"password"`
			Email    string `json:"email"`
		}

		decoder := json.NewDecoder(r.Body)
		params := parameters{}
		err := decoder.Decode(&params)
		if err != nil {
			log.Printf("Error decoding parameters: %s", err)
			respondWithError(w, http.StatusInternalServerError, "Something went wrong")
			return
		}

		hashedPassword, err := auth.HashPassword(params.Password)
		if err != nil {
			log.Printf("Error hashing the password: %s", err)
			respondWithError(w, http.StatusInternalServerError, "Something went wrong")
		}

		user, err := apiCfg.db.CreateUser(ctx, database.CreateUserParams{
			Email:          params.Email,
			HashedPassword: hashedPassword,
		})
		if err != nil {
			log.Printf("Error creating a user: %s", err)
			respondWithError(w, http.StatusInternalServerError, "Something went wrong")
			return
		}

		type User struct {
			ID           uuid.UUID `json:"id"`
			CreatedAt    time.Time `json:"created_at"`
			UpdatedAt    time.Time `json:"updated_at"`
			Email        string    `json:"email"`
			Token        string    `json:"token,omitempty"`
			RefreshToken string    `json:"refresh_token,omitempty"`
			IsChirpyRed  bool      `json:"is_chirpy_red"`
		}

		respondWithJSON(w, http.StatusCreated, User{
			ID:          user.ID,
			CreatedAt:   user.CreatedAt,
			UpdatedAt:   user.UpdatedAt,
			Email:       user.Email,
			IsChirpyRed: user.IsChirpyRed,
		})
	})

	mux.HandleFunc("PUT /api/users", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		token, err := auth.GetBearerToken(r.Header)
		if err != nil {
			respondWithError(w, http.StatusUnauthorized, "Couldn't find JWT")
			return
		}

		userID, err := auth.ValidateJWT(token, apiCfg.jwtSecret)
		if err != nil {
			respondWithError(w, http.StatusUnauthorized, "Couldn't validate JWT")
			return
		}

		type parameters struct {
			Password string `json:"password"`
			Email    string `json:"email"`
		}

		decoder := json.NewDecoder(r.Body)
		params := parameters{}
		err = decoder.Decode(&params)
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "Couldn't decode parameters")
			return
		}

		hashedPassword, err := auth.HashPassword(params.Password)
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "Couldn't hash password")
			return
		}

		user, err := apiCfg.db.UpdateUser(ctx, database.UpdateUserParams{
			Email:          params.Email,
			HashedPassword: hashedPassword,
			ID:             userID,
		})
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "Couldn't update user")
			return
		}
		type User struct {
			ID           uuid.UUID `json:"id"`
			CreatedAt    time.Time `json:"created_at"`
			UpdatedAt    time.Time `json:"updated_at"`
			Email        string    `json:"email"`
			Token        string    `json:"token,omitempty"`
			RefreshToken string    `json:"refresh_token,omitempty"`
			IsChirpyRed  bool      `json:"is_chirpy_red"`
		}

		respondWithJSON(w, http.StatusOK, User{
			ID:          user.ID,
			CreatedAt:   user.CreatedAt,
			UpdatedAt:   user.UpdatedAt,
			Email:       user.Email,
			Token:       token,
			IsChirpyRed: user.IsChirpyRed,
		})
	})

	mux.HandleFunc("POST /api/login", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		type parameters struct {
			Password string `json:"password"`
			Email    string `json:"email"`
		}

		decoder := json.NewDecoder(r.Body)
		params := parameters{}
		err := decoder.Decode(&params)
		if err != nil {
			log.Printf("Error decoding parameters: %s", err)
			respondWithError(w, http.StatusInternalServerError, "Something went wrong")
			return
		}

		user, err := apiCfg.db.GetUser(ctx, params.Email)
		if err != nil {
			log.Printf("Error getting the user by email: %s", err)
			respondWithError(w, http.StatusInternalServerError, "Something went wrong")
			return
		}

		passwordMatch, err := auth.CheckPasswordHash(params.Password, user.HashedPassword)
		if err != nil {
			log.Printf("Error hashing the password: %s", err)
			respondWithError(w, http.StatusInternalServerError, "Something went wrong")
			return
		}

		if !passwordMatch {
			respondWithError(w, http.StatusUnauthorized, "Incorrect email or password")
			return
		}

		accessToken, err := auth.MakeJWT(user.ID, apiCfg.jwtSecret, time.Hour)
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "Couldn't create access JWT")
			return
		}

		refreshToken := auth.MakeRefreshToken()
		_, err = apiCfg.db.CreateRefreshToken(ctx, database.CreateRefreshTokenParams{
			Token:     refreshToken,
			UserID:    user.ID,
			ExpiresAt: time.Now().UTC().Add(time.Hour * 24 * 60),
		})
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "Couldn't save refresh token")
			return
		}

		type User struct {
			ID           uuid.UUID `json:"id"`
			CreatedAt    time.Time `json:"created_at"`
			UpdatedAt    time.Time `json:"updated_at"`
			Email        string    `json:"email"`
			Token        string    `json:"token,omitempty"`
			RefreshToken string    `json:"refresh_token,omitempty"`
			IsChirpyRed  bool      `json:"is_chirpy_red"`
		}

		respondWithJSON(w, http.StatusOK, User{
			ID:           user.ID,
			CreatedAt:    user.CreatedAt,
			UpdatedAt:    user.UpdatedAt,
			Email:        user.Email,
			Token:        accessToken,
			RefreshToken: refreshToken,
			IsChirpyRed:  user.IsChirpyRed,
		})
	})

	mux.HandleFunc("POST /api/refresh", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		refreshToken, err := auth.GetBearerToken(r.Header)
		if err != nil {
			respondWithError(w, http.StatusUnauthorized, "Couldn't find token")
			return
		}

		user, err := apiCfg.db.GetUserFromRefreshToken(ctx, refreshToken)
		if err != nil {
			respondWithError(w, http.StatusUnauthorized, "Couldn't get user for refresh token")
			return
		}

		accessToken, err := auth.MakeJWT(user.ID, apiCfg.jwtSecret, time.Hour)
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "Couldn't create access token")
			return
		}

		type response struct {
			Token string `json:"token"`
		}

		respondWithJSON(w, http.StatusOK, response{
			Token: accessToken,
		})
	})

	mux.HandleFunc("POST /api/revoke", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		refreshToken, err := auth.GetBearerToken(r.Header)
		if err != nil {
			respondWithError(w, http.StatusBadRequest, "Couldn't find token")
			return
		}

		_, err = apiCfg.db.RevokeRefreshToken(ctx, refreshToken)
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "Couldn't revoke session")
			return
		}

		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /api/chirps", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		token, err := auth.GetBearerToken(r.Header)
		if err != nil {
			respondWithError(w, http.StatusUnauthorized, "401 Unauthorized")
			return
		}

		userID, err := auth.ValidateJWT(token, apiCfg.jwtSecret)
		if err != nil {
			respondWithError(w, http.StatusUnauthorized, "401 Unauthorized")
			return
		}

		type parameters struct {
			Body string `json:"body"`
		}

		profane := map[string]bool{
			"kerfuffle": true,
			"sharbert":  true,
			"fornax":    true,
		}

		decoder := json.NewDecoder(r.Body)
		params := parameters{}
		err = decoder.Decode(&params)
		if err != nil {
			log.Printf("Error decoding parameters: %s", err)
			respondWithError(w, http.StatusInternalServerError, "Something went wrong")
			return
		}

		if len(params.Body) > 140 {
			respondWithError(w, http.StatusBadRequest, "Chirp is too long")
			return
		}

		words := strings.Split(params.Body, " ")

		for i, word := range words {
			if profane[strings.ToLower(word)] {
				words[i] = "****"
			}
		}

		cleanedBody := strings.Join(words, " ")

		chirp, err := apiCfg.db.CreateChirp(ctx, database.CreateChirpParams{
			Body:   cleanedBody,
			UserID: userID,
		})

		type returnChirp struct {
			ID        uuid.UUID `json:"id"`
			CreatedAt time.Time `json:"created_at"`
			UpdatedAt time.Time `json:"updated_at"`
			Body      string    `json:"body"`
			UserId    uuid.UUID `json:"user_id"`
		}

		respondWithJSON(w, http.StatusCreated, returnChirp{
			ID:        chirp.ID,
			CreatedAt: chirp.CreatedAt,
			UpdatedAt: chirp.UpdatedAt,
			Body:      chirp.Body,
			UserId:    chirp.UserID,
		})
	})

	mux.HandleFunc("GET /api/chirps", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		authorIDString := r.URL.Query().Get("author_id")
		sortDirection := r.URL.Query().Get("sort")
		if sortDirection != "desc" {
			sortDirection = "asc"
		}

		var dbChirps []database.Chirp
		var err error

		if authorIDString != "" {
			authorID, parseErr := uuid.Parse(authorIDString)
			if parseErr != nil {
				respondWithError(w, http.StatusBadRequest, "Invalid author ID")
				return
			}
			dbChirps, err = apiCfg.db.GetChirpsByAuthor(ctx, authorID)
		} else {
			dbChirps, err = apiCfg.db.GetChirps(ctx)
		}

		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "Couldn't retrieve chirps")
			return
		}

		type returnChirp struct {
			ID        uuid.UUID `json:"id"`
			CreatedAt time.Time `json:"created_at"`
			UpdatedAt time.Time `json:"updated_at"`
			Body      string    `json:"body"`
			UserId    uuid.UUID `json:"user_id"`
		}

		chirps := []returnChirp{}
		for _, dbChirp := range dbChirps {
			chirps = append(chirps, returnChirp{
				ID:        dbChirp.ID,
				CreatedAt: dbChirp.CreatedAt,
				UpdatedAt: dbChirp.UpdatedAt,
				Body:      dbChirp.Body,
				UserId:    dbChirp.UserID,
			})
		}

		sort.Slice(chirps, func(i, j int) bool {
			if sortDirection == "desc" {
				return chirps[i].CreatedAt.After(chirps[j].CreatedAt)
			}
			return chirps[i].CreatedAt.Before(chirps[j].CreatedAt)
		})

		respondWithJSON(w, http.StatusOK, chirps)
	})

	mux.HandleFunc("DELETE /api/chirps/{chirpID}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		chirpIDString := r.PathValue("chirpID")
		chirpID, err := uuid.Parse(chirpIDString)
		if err != nil {
			respondWithError(w, http.StatusBadRequest, "Invalid chirp ID")
			return
		}
		token, err := auth.GetBearerToken(r.Header)
		if err != nil {
			respondWithError(w, http.StatusUnauthorized, "Couldn't find JWT")
			return
		}

		userID, err := auth.ValidateJWT(token, apiCfg.jwtSecret)
		if err != nil {
			respondWithError(w, http.StatusUnauthorized, "Couldn't validate JWT")
			return
		}

		chirp, err := apiCfg.db.GetChirp(ctx, chirpID)
		if err != nil {
			respondWithError(w, http.StatusNotFound, "Couldn't get chirp")
			return
		}

		if chirp.UserID != userID {
			respondWithError(w, http.StatusForbidden, "You can't delete this chirp")
			return
		}

		err = apiCfg.db.DeleteChirp(ctx, chirpID)
		if err != nil {
			respondWithError(w, http.StatusInternalServerError, "Couldn't delete chirp")
			return
		}

		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("GET /api/chirps/{chirpID}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		chirpIDString := r.PathValue("chirpID")

		chirpID, err := uuid.Parse(chirpIDString)
		if err != nil {
			respondWithError(w, http.StatusBadRequest, "Invalid chirp ID")
			return
		}

		chirp, err := apiCfg.db.GetChirp(ctx, chirpID)
		if err != nil {
			log.Printf("Error getting the chirp: %s", err)
			respondWithError(w, http.StatusNotFound, "Something went wrong")
			return
		}

		type returnChirp struct {
			ID        uuid.UUID `json:"id"`
			CreatedAt time.Time `json:"created_at"`
			UpdatedAt time.Time `json:"updated_at"`
			Body      string    `json:"body"`
			UserId    uuid.UUID `json:"user_id"`
		}

		respondWithJSON(w, http.StatusOK, returnChirp{
			ID:        chirp.ID,
			CreatedAt: chirp.CreatedAt,
			UpdatedAt: chirp.UpdatedAt,
			Body:      chirp.Body,
			UserId:    chirp.UserID,
		})
	})

	mux.HandleFunc("POST /api/polka/webhooks", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		apiKey, err := auth.GetAPIKey(r.Header)
		if err != nil || apiKey != apiCfg.polkaKey {
			respondWithError(w, http.StatusUnauthorized, "Unauthorized")
			return
		}

		type parameters struct {
			Event string `json:"event"`
			Data  struct {
				UserID uuid.UUID `json:"user_id"`
			} `json:"data"`
		}

		decoder := json.NewDecoder(r.Body)
		params := parameters{}
		err = decoder.Decode(&params)
		if err != nil {
			respondWithError(w, http.StatusBadRequest, "Couldn't decode parameters")
			return
		}

		if params.Event != "user.upgraded" {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		_, err = apiCfg.db.UpgradeToChirpyRed(ctx, params.Data.UserID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				respondWithError(w, http.StatusNotFound, "Couldn't find user")
				return
			}
			respondWithError(w, http.StatusInternalServerError, "Couldn't update user")
			return
		}

		w.WriteHeader(http.StatusNoContent)
	})

	srv := &http.Server{
		Addr:    ":8080",
		Handler: mux,
	}

	fmt.Printf("Server listening on http://localhost%s\n", srv.Addr)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
