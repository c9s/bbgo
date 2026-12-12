# Adanos Reddit Crypto Market Sentiment

An optional read-only data source for aggregate sentiment and activity across
crypto discussions on Reddit. It requires an Adanos API key and does not use
exchange credentials.

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/c9s/bbgo/pkg/datasource/adanos"
)

func main() {
	client := adanos.New(os.Getenv("ADANOS_API_KEY"))
	reading, err := client.QueryMarketSentiment(context.Background(), "", "")
	if err != nil {
		log.Fatal(err)
	}
	if reading.SentimentScore == nil {
		fmt.Println("No sentiment score is available.")
		return
	}
	fmt.Printf("Reddit crypto sentiment: %.3f (%d mentions)\n",
		*reading.SentimentScore, reading.Mentions)
}
```

For a specific window, pass inclusive UTC dates in `YYYY-MM-DD` format.
Empty strings use the API's defaults. A missing score is distinct from a
neutral score of zero. See the [API documentation](https://api.adanos.com/docs).
