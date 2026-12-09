package arc

import (
	"errors"
	"fmt"

	"github.com/tinylib/msgp/msgp"

	"github.com/influxdata/telegraf"
)

// cell is a value present in a column at the given row
type cell struct {
	row   int
	value any
}

// group collects the metrics of one measurement in Arc's columnar format.
// Only the cells present in the metrics are stored, the missing cells are
// written as nil when encoding the group.
type group struct {
	name    string
	rows    int
	order   []string
	columns map[string][]cell
	times   []int64
	err     error
}

func (g *group) add(m telegraf.Metric) {
	for _, f := range m.FieldList() {
		g.addCell(f.Key, f.Value)
	}
	for _, t := range m.TagList() {
		g.addCell(t.Key, t.Value)
	}
	g.times = append(g.times, m.Time().UnixMilli())
	g.rows++
}

func (g *group) addCell(key string, value any) {
	if g.err != nil {
		return
	}

	// The column name "time" is reserved for the timestamp and each column
	// can only hold one value per row.
	if key == "time" {
		g.err = errors.New(`column "time" is reserved for the timestamp`)
		return
	}
	cells, found := g.columns[key]
	if found && cells[len(cells)-1].row == g.rows {
		g.err = fmt.Errorf("column %q has multiple entries in one row; potential field and tag name collision", key)
		return
	}
	if !found {
		g.order = append(g.order, key)
	}
	g.columns[key] = append(cells, cell{row: g.rows, value: value})
}

func (g *group) write(w *msgp.Writer) error {
	if err := w.WriteMapHeader(2); err != nil {
		return err
	}
	if err := w.WriteString("m"); err != nil {
		return err
	}
	if err := w.WriteString(g.name); err != nil {
		return err
	}
	if err := w.WriteString("columns"); err != nil {
		return err
	}
	if err := w.WriteMapHeader(uint32(len(g.order) + 1)); err != nil {
		return err
	}

	for _, key := range g.order {
		if err := w.WriteString(key); err != nil {
			return err
		}
		if err := w.WriteArrayHeader(uint32(g.rows)); err != nil {
			return err
		}

		// Write the value of the cell if it belongs to the current row,
		// otherwise the cell is missing in that row so write nil.
		cells := g.columns[key]
		var idx int
		for row := range g.rows {
			if idx < len(cells) && cells[idx].row == row {
				if err := w.WriteIntf(cells[idx].value); err != nil {
					return err
				}
				idx++
				continue
			}
			if err := w.WriteNil(); err != nil {
				return err
			}
		}
	}

	if err := w.WriteString("time"); err != nil {
		return err
	}
	if err := w.WriteArrayHeader(uint32(g.rows)); err != nil {
		return err
	}
	for _, t := range g.times {
		if err := w.WriteInt64(t); err != nil {
			return err
		}
	}

	return nil
}
