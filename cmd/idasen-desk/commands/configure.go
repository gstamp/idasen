package commands

import (
	"fmt"
	"idasen-desk/internal/blue"
	"idasen-desk/internal/config"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	log "github.com/sirupsen/logrus"
	"github.com/urfave/cli/v2"
)

func handleSelectionOfDevice(o *blue.Discovery, c *config.Configuration, path string) {
	c.ConnectionAddress = o.Address.String()
	c.LocalName = o.LocalName

	if err := c.Save(path); err != nil {
		log.Fatal(err)
	}
}

func discoveryPrimaryLabel(d *blue.Discovery) string {
	if d.LocalName != "" {
		return d.LocalName
	}
	if d.HasDeskService {
		return "IDÅSEN / Linak desk (no broadcast name)"
	}
	return "Unknown BLE device"
}

func discoverySecondaryLabel(d *blue.Discovery) string {
	return fmt.Sprintf("%s · RSSI %d dBm", d.Address.String(), d.RSSI)
}

func HeaderPrimitive(c *config.Configuration) tview.Primitive {
	name := c.ConnectionAddress

	if c.LocalName != "" {
		name = fmt.Sprintf("%s (%s)", name, c.LocalName)
	}

	value := tview.NewTextView().
		SetTextAlign(tview.AlignCenter).
		SetText(fmt.Sprintf("current: %s", name))

	value.SetBackgroundColor(tcell.ColorDefault)
	return value
}

func Configure(_ *cli.Context, args InputFlags) (err error) {
	configuration, err := config.Load(args.ConfigPath)
	if err != nil {
		return err
	}

	done := make(chan struct{})

	values, err := blue.UniqueScan(done)
	if err != nil {
		return fmt.Errorf("failed to start unique scan, %w", err)
	}

	list := tview.NewList().ShowSecondaryText(true)

	hint := tview.NewTextView().
		SetTextAlign(tview.AlignCenter).
		SetText("Pick a row: Enter to save · Esc or q to quit without saving")

	grid := tview.NewGrid().
		SetRows(3, 0, 2).
		SetColumns(30, 0, 30).
		SetBorders(true).
		AddItem(HeaderPrimitive(configuration), 0, 0, 1, 3, 0, 0, false)

	grid.AddItem(list, 1, 0, 1, 3, 0, 0, true)
	grid.AddItem(hint, 2, 0, 1, 3, 0, 0, false)

	grid.SetBackgroundColor(tcell.ColorDefault)
	list.SetBackgroundColor(tcell.ColorDefault)
	hint.SetBackgroundColor(tcell.ColorDefault)

	var discoveries []*blue.Discovery
	addrIndex := map[string]int{}
	app := tview.NewApplication()

	app.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		switch event.Key() {
		case tcell.KeyEsc:
		case tcell.Key('q'):
			app.Stop()
			return event
		}
		return event
	})

	go func() {
		for d := range values {
			d := d
			key := d.Address.String()
			app.QueueUpdateDraw(func() {
				main := discoveryPrimaryLabel(d)
				sec := discoverySecondaryLabel(d)
				if idx, ok := addrIndex[key]; ok {
					discoveries[idx] = d
					list.SetItemText(idx, main, sec)
					return
				}
				idx := len(discoveries)
				discoveries = append(discoveries, d)
				addrIndex[key] = idx
				list.AddItem(main, sec, 0, func() {
					handleSelectionOfDevice(discoveries[idx], configuration, args.ConfigPath)
					close(done)
					app.Stop()
				})
			})
		}
	}()

	return app.SetRoot(grid, true).
		EnableMouse(false).
		Run()
}
