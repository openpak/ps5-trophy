package store

import (
	"context"
	"log/slog"
	"sort"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	pb "openpak/ps5-trophy/internal/achievementspb"
)

// Network is the account-core link namespace the achievements service files PlayStation
// trophies under (shared with np-trophy: a cross-gen set earned on PS4 shows on PS5).
const Network = "np"

const (
	callTimeout    = 5 * time.Second
	maxRecvMsgSize = 32 << 20 // 32 MiB; list replies can exceed gRPC's 4 MiB default
)

// Achievements is the durable Store: trophy set definitions stay in the read-only Catalog
// (loaded from JSON files and uploaded via UpsertCatalogue), and every earned trophy lives
// in the neutral achievements core. Zero player state is held in process memory.
type Achievements struct {
	*Catalog
	Client pb.AchievementsClient
	Log    *slog.Logger
}

var _ Store = (*Achievements)(nil)

// DialAchievements connects to the achievements service (gRPC) and presents the internal key on
// every call. extra lets tests add a dialer.
func DialAchievements(addr, key string, log *slog.Logger, extra ...grpc.DialOption) (*Achievements, *grpc.ClientConn, error) {
	opts := append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxRecvMsgSize)),
		grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, inv grpc.UnaryInvoker, o ...grpc.CallOption) error {
			return inv(metadata.AppendToOutgoingContext(ctx, "x-internal-key", key), method, req, reply, cc, o...)
		}),
	}, extra...)
	conn, err := grpc.NewClient(addr, opts...)
	if err != nil {
		return nil, nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Achievements{Catalog: NewCatalog(), Client: pb.NewAchievementsClient(conn), Log: log}, conn, nil
}

// AddSet validates and registers s in the local read-only Catalog and syncs its definition to
// the achievements core via UpsertCatalogue (logged if the core is momentarily unreachable).
func (a *Achievements) AddSet(s Set) error {
	if err := a.Catalog.AddSet(s); err != nil {
		return err
	}
	if a.Client == nil {
		return nil
	}
	stored, _ := a.Catalog.Set(s.NpCommunicationID)
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	if err := a.upsertCatalogue(ctx, stored); err != nil {
		a.Log.Warn("achievements catalogue sync failed", "set", stored.NpCommunicationID, "err", err)
	}
	return nil
}

func (a *Achievements) upsertCatalogue(ctx context.Context, s Set) error {
	groups := make([]*pb.Group, 0, len(s.Groups))
	var items []*pb.Item
	var pos uint32
	for _, g := range s.Groups {
		groups = append(groups, &pb.Group{
			Id:          g.ID,
			Name:        g.Name,
			Description: g.Detail,
			Image:       g.IconURL,
		})
		for _, t := range g.Trophies {
			pos++
			hidden := t.Hidden
			it := &pb.Item{
				Id:          strconv.Itoa(t.ID),
				GroupId:     g.ID,
				Kind:        "achievement",
				Name:        t.Name,
				Description: t.Detail,
				Grade:       t.Type,
				Hidden:      &hidden,
				Image:       t.IconURL,
				Position:    pos,
			}
			if t.ProgressTargetValue != "" {
				if n, err := strconv.ParseUint(t.ProgressTargetValue, 10, 32); err == nil {
					v := uint32(n)
					it.ProgressTarget = &v
				}
			}
			items = append(items, it)
		}
	}
	_, err := a.Client.UpsertCatalogue(ctx, &pb.UpsertCatalogueRequest{
		Ref:       &pb.TitleRef{Network: Network, Title: s.NpCommunicationID},
		TitleName: s.Name,
		Groups:    groups,
		Items:     items,
	})
	return err
}

func (a *Achievements) Unlock(ctx context.Context, account, id string, trophyID int, at time.Time) error {
	s, ok := a.Set(id)
	if !ok {
		return ErrNoSet
	}
	var trophy *Trophy
	group := ""
	for gi := range s.Groups {
		for ti := range s.Groups[gi].Trophies {
			if s.Groups[gi].Trophies[ti].ID == trophyID {
				trophy, group = &s.Groups[gi].Trophies[ti], s.Groups[gi].ID
			}
		}
	}
	if trophy == nil {
		return ErrNoTrophy
	}
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	_, err := a.Client.Unlock(cctx, &pb.UnlockRequest{
		Ref: &pb.TitleRef{Network: Network, Title: id}, Account: account,
		Unlocks: []*pb.UnlockItem{{AchievementId: strconv.Itoa(trophyID), UnlockedUnix: at.Unix(), Progress: 100, Grade: trophy.Type, GroupId: group}},
	})
	return err
}

func (a *Achievements) Earnings(ctx context.Context, account, id string) (map[int]Earned, error) {
	out := map[int]Earned{}
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	res, err := a.Client.ListUnlocks(cctx, &pb.ListUnlocksRequest{Ref: &pb.TitleRef{Network: Network, Title: id}, Account: account})
	if err != nil {
		a.Log.Error("achievements read", "err", err)
		return nil, err
	}
	for _, t := range res.GetTitles() {
		for _, u := range t.GetUnlocks() {
			n, err := strconv.Atoi(u.GetAchievementId())
			if err != nil || u.GetUnlockedUnix() == 0 {
				continue
			}
			out[n] = Earned{At: time.Unix(u.GetUnlockedUnix(), 0).UTC(), Progress: 100}
		}
	}
	return out, nil
}

func (a *Achievements) Played(ctx context.Context, account string) ([]string, error) {
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	res, err := a.Client.ListUnlocks(cctx, &pb.ListUnlocksRequest{Ref: &pb.TitleRef{Network: Network}, Account: account})
	if err != nil {
		a.Log.Error("achievements read", "err", err)
		return nil, err
	}
	var out []string
	for _, t := range res.GetTitles() {
		if t.GetNativeId() == "" {
			continue
		}
		for _, u := range t.GetUnlocks() {
			if u.GetUnlockedUnix() != 0 {
				out = append(out, t.GetNativeId())
				break
			}
		}
	}
	sort.Strings(out)
	return out, nil
}
