package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

func TestLoadRecentEventClustersUsesBoundedQueriesAndClosesPrimaryRows(t *testing.T) {
	mock := newStatefulClusterDB(nil)
	now := time.Now().UTC()
	for id := int64(1); id <= 50; id++ {
		mock.clusters[id] = &mockClusterRow{
			id: id, repNewsID: id, repSource: "sec_edgar", repTitle: fmt.Sprintf("NVIDIA earnings update %d $NVDA", id),
			repContent: "reported quarterly results", firstSeen: now.Add(-time.Hour), lastSeen: now, newsCount: 1, sourceCount: 1, sourcesJSON: "[]",
		}
	}
	db := sql.OpenDB(mock)
	defer db.Close()
	svc := NewServiceWithDB(db, mwcfg.Config{})
	clusters, err := svc.loadRecentEventClusters(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(clusters) != 50 {
		t.Fatalf("loaded %d clusters, want 50", len(clusters))
	}
	if mock.queryCount > 4 {
		t.Fatalf("load used %d SQL queries, want <=4", mock.queryCount)
	}
	if mock.queryWhileRows != 0 {
		t.Fatalf("issued %d queries while primary cursor was open", mock.queryWhileRows)
	}
}

func TestDynamicDirectoryCrossLanguageAnchorsSupportClustering(t *testing.T) {
	dir := llm.NewEntityAnchorDirectory([]llm.DirectoryInstrument{
		{Market: "CN", Symbol: "600036.SH", Name: "招商银行股份有限公司"},
		{Market: "CN", Symbol: "600036.SH", Name: "China Merchants Bank"},
		{Market: "US", Symbol: "JD", Name: "JD.com, Inc."},
		{Market: "US", Symbol: "JD", Name: "京东"},
	})
	for _, pair := range [][2]string{{"招商银行业绩超预期", "China Merchants Bank earnings beat"}, {"京东中标重大合同", "JD.com wins a major order"}} {
		a := llm.ExtractEntityAnchorsWithDir(pair[0], dir)
		b := llm.ExtractEntityAnchorsWithDir(pair[1], dir)
		ta := llm.ExtractEventTopicTags(pair[0])
		tb := llm.ExtractEventTopicTags(pair[1])
		now := time.Now().UTC()
		cluster := &activeEventCluster{LastSeen: now, EntityAnchors: a, TopicTags: ta, SparseVec: llm.SparseNgramVector(pair[0]), SimHash: llm.ComputeSimHash64(pair[0])}
		matched, score := matchBestClusterWithAnchors([]*activeEventCluster{cluster}, nil, llm.SparseNgramVector(pair[1]), llm.ComputeSimHash64(pair[1]), b, tb, now.Add(time.Hour))
		if len(a) == 0 || len(b) == 0 || a[0] != b[0] || matched != cluster || score < 0.75 {
			t.Errorf("dynamic names did not align: %q=%v %q=%v", pair[0], a, pair[1], b)
		}
	}
}

func TestClusterNeverMergesOpposingGuidanceOrRating(t *testing.T) {
	now := time.Now().UTC()
	upTitle := "英伟达宣布上调四季度营收指引，业绩展望强劲 ($NVDA)"
	downTitle := "英伟达宣布下调四季度营收指引，业绩展望承压 ($NVDA)"
	cluster := &activeEventCluster{
		ClusterID:     1,
		LastSeen:      now,
		EntityAnchors: llm.ExtractEntityAnchors(upTitle),
		TopicTags:     llm.ExtractEventTopicTags(upTitle),
		SparseVec:     llm.SparseNgramVector(upTitle),
		SimHash:       llm.ComputeSimHash64(upTitle),
	}
	matched, score := matchBestClusterWithAnchors(
		[]*activeEventCluster{cluster},
		nil,
		llm.SparseNgramVector(downTitle),
		llm.ComputeSimHash64(downTitle),
		llm.ExtractEntityAnchors(downTitle),
		llm.ExtractEventTopicTags(downTitle),
		now.Add(10*time.Minute),
	)
	if matched != nil || score != 0 {
		t.Fatalf("opposing guidance stories must not merge even with high textual overlap: matched=%+v score=%.3f", matched, score)
	}
}
