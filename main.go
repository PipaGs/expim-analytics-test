package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
)

func main() {
	dbPath := flag.String("db", "expim.sqlite", "Путь к файлу SQLite")
	port := flag.Int("port", 8000, "Порт на 127.0.0.1")
	flag.Parse()

	if err := InitDB(*dbPath); err != nil {
		log.Fatalf("expim: инициализация базы: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(*port))
	if err != nil {
		log.Fatalf("expim: запуск сервера: %v", err)
	}
	// Печатаем фактический адрес: при --port 0 ОС выбирает свободный порт.
	fmt.Printf("http://%s/\n", listener.Addr().String())
	server := &http.Server{Handler: newHandler(*dbPath)}
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("expim: сервер: %v", err)
	}
}
