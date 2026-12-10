package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/mdallastella/ptah/internal/pw"
)

func newDevicesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "devices",
		Short: "Show which devices ptah would record",
		Long: `Show the default output device and microphone ptah follows, whether it
could link to them, and the graph rate. It briefly connects to both, so
the microphone-in-use indicator may light up for a moment.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := pw.Start(pw.Config{})
			if err != nil {
				return err
			}
			defer c.Close()

			// Wait briefly for links and for the first cycle (to learn the rate).
			bufs := [3][]float32{make([]float32, 4096), make([]float32, 4096), make([]float32, 4096)}
			rate := 0
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if n, r := c.Read(bufs[0], bufs[1], bufs[2]); n > 0 {
					rate = r
				}
				st := c.Status()
				if rate != 0 && st.MicLinked && st.SystemLinked {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			st := c.Status()
			if st.Err != nil {
				return st.Err
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "output  %s\n", describe(st.Sink, st.SystemLinked))
			fmt.Fprintf(out, "mic     %s\n", describe(st.Source, st.MicLinked))
			if rate != 0 {
				fmt.Fprintf(out, "rate    %d Hz", rate)
				if rate != 48000 {
					fmt.Fprint(out, " (resampled to 48000 Hz)")
				}
				fmt.Fprintln(out)
			}
			return nil
		},
	}
}

func describe(name string, linked bool) string {
	switch {
	case name == "":
		return "(no default device)"
	case linked:
		return name
	default:
		return name + "  (not linked)"
	}
}
