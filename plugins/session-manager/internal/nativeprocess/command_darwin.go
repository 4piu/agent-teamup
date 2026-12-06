package nativeprocess

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func (command *Command) Start() error {
	if command.groupProbe {
		return command.startGroupProbe()
	}
	if command.Err != nil {
		return command.Err
	}
	keeper, err := os.Executable()
	if err != nil {
		return err
	}
	appPath := command.Path
	if !filepath.IsAbs(appPath) && command.Dir != "" {
		appPath = filepath.Join(command.Dir, appPath)
	}
	appPath, err = filepath.Abs(appPath)
	if err != nil {
		return err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	ackReader, ackWriter, err := os.Pipe()
	if err != nil {
		writer.Close()
		return err
	}
	defer ackWriter.Close()

	parentFD := 3 + len(command.ExtraFiles)
	command.ExtraFiles = append(command.ExtraFiles, reader, ackWriter)
	command.Env = append(command.Environ(), keeperAckEnv+"="+strconv.Itoa(parentFD+1))
	command.Path = keeper
	command.Args = append([]string{keeper, "keep", "--parent-fd", strconv.Itoa(parentFD), "--", appPath}, command.Args[1:]...)
	if err := command.Cmd.Start(); err != nil {
		ackReader.Close()
		writer.Close()
		return err
	}
	ackWriter.Close()
	var ack [4]byte
	if err := ackReader.SetReadDeadline(time.Now().Add(5 * time.Second)); err == nil {
		_, err = io.ReadFull(ackReader, ack[:])
		if err == nil {
			command.appPID = int(binary.BigEndian.Uint32(ack[:]))
			if command.appPID > 0 && ackReader.SetReadDeadline(time.Time{}) == nil {
				go func() {
					// A keeper can hand a surviving group to another process.
					// Its acknowledgement pipe stays open until supervision ends.
					_, _ = io.Copy(io.Discard, ackReader)
					_ = ackReader.Close()
					_ = writer.Close()
				}()
				return nil
			}
		}
	}
	ackReader.Close()
	writer.Close()
	_ = command.Cmd.Wait()
	return errors.New("keeper did not report the app PID")
}
