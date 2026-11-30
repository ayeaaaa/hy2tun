package manager

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// FleetGraphNodeView is one node in the manager topology. Href is relative to
// the manager base path; the template prepends BasePath.
type FleetGraphNodeView struct {
	ID     string
	Label  string
	Sub    string
	Href   string
	X      int
	Y      int
	Online bool
	Kind   string
}

// FleetGraphEdgeView is one client-to-server edge.
type FleetGraphEdgeView struct {
	D      string
	Online bool
}

// FleetGraphView is the server-rendered topology. It is intentionally simple:
// no graph library, no client-side layout, just deterministic SVG coordinates.
type FleetGraphView struct {
	Width   int
	Height  int
	Servers []FleetGraphNodeView
	Clients []FleetGraphNodeView
	Edges   []FleetGraphEdgeView
}

// BuildFleetGraph lays out all servers on the left and all aggregated clients
// on the right. Server-only nodes remain visible even when they have no clients.
func BuildFleetGraph(clients []FleetClientView, servers []ServerView) FleetGraphView {
	const (
		width     = 1000
		serverX   = 145
		clientX   = 855
		rowHeight = 92
		top       = 80
	)
	rows := len(clients)
	if len(servers) > rows {
		rows = len(servers)
	}
	height := top*2 + (rows-1)*rowHeight
	if height < 300 {
		height = 300
	}
	graph := FleetGraphView{Width: width, Height: height}

	serverNodes := make(map[string]FleetGraphNodeView, len(servers))
	for index, server := range servers {
		node := FleetGraphNodeView{
			ID:     server.ID,
			Label:  server.Name,
			Sub:    server.BaseURL,
			Href:   "servers/" + server.ID,
			X:      serverX,
			Y:      top + index*rowHeight,
			Online: server.State == ServerStateOnline,
			Kind:   "server",
		}
		serverNodes[server.ID] = node
		graph.Servers = append(graph.Servers, node)
	}

	clientNodes := make(map[string]FleetGraphNodeView, len(clients))
	for index, client := range clients {
		node := FleetGraphNodeView{
			ID:     client.ID,
			Label:  client.DisplayName(),
			Sub:    client.ID,
			Href:   "clients/" + client.PathID(),
			X:      clientX,
			Y:      top + index*rowHeight,
			Online: client.Online,
			Kind:   "client",
		}
		clientNodes[client.ID] = node
		graph.Clients = append(graph.Clients, node)
	}

	for _, client := range clients {
		clientNode, ok := clientNodes[client.ID]
		if !ok {
			continue
		}
		for _, connection := range client.Servers {
			serverNode, ok := serverNodes[connection.ServerID]
			if !ok {
				continue
			}
			graph.Edges = append(graph.Edges, FleetGraphEdgeView{
				D:      edgePath(serverNode.X+100, serverNode.Y, clientNode.X-110, clientNode.Y),
				Online: connection.Online && serverNode.Online,
			})
		}
	}
	return graph
}

// BuildClientGraph renders one client at the center and its connected servers
// around it. The client node is the only entry in Clients.
func BuildClientGraph(client FleetClientView) FleetGraphView {
	const (
		width  = 1000
		height = 560
		cx     = width / 2
		cy     = height / 2
		radius = 190
	)
	graph := FleetGraphView{Width: width, Height: height}
	clientNode := FleetGraphNodeView{
		ID:     client.ID,
		Label:  client.DisplayName(),
		Sub:    client.ID,
		Href:   "clients/" + client.PathID(),
		X:      cx,
		Y:      cy,
		Online: client.Online,
		Kind:   "client",
	}
	graph.Clients = append(graph.Clients, clientNode)

	servers := append([]FleetClientServerView(nil), client.Servers...)
	sort.Slice(servers, func(a, b int) bool {
		if servers[a].ServerName == servers[b].ServerName {
			return servers[a].ServerID < servers[b].ServerID
		}
		return servers[a].ServerName < servers[b].ServerName
	})
	for index, server := range servers {
		angle := -math.Pi/2 + (2*math.Pi*float64(index))/float64(maxInt(len(servers), 1))
		x := cx + int(math.Cos(angle)*radius)
		y := cy + int(math.Sin(angle)*radius)
		node := FleetGraphNodeView{
			ID:     server.ServerID,
			Label:  server.ServerName,
			Sub:    server.BaseURL,
			Href:   "servers/" + server.ClientPath(),
			X:      x,
			Y:      y,
			Online: server.Online,
			Kind:   "server",
		}
		graph.Servers = append(graph.Servers, node)
		graph.Edges = append(graph.Edges, FleetGraphEdgeView{
			D:      edgePath(clientNode.X, clientNode.Y, x, y),
			Online: server.Online,
		})
	}
	return graph
}

func edgePath(x1, y1, x2, y2 int) string {
	middle := (x1 + x2) / 2
	return fmt.Sprintf("M %d %d C %d %d, %d %d, %d %d",
		x1, y1, middle, y1, middle, y2, x2, y2)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// GraphSubtitle keeps long upstream URLs readable in the SVG.
func (n FleetGraphNodeView) GraphSubtitle() string {
	sub := strings.TrimSpace(n.Sub)
	if len([]rune(sub)) <= 32 {
		return sub
	}
	return string([]rune(sub)[:29]) + "…"
}
