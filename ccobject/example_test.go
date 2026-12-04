package ccobject

import (
	"context"
	"errors"
	"fmt"
	"os"
)

func exampleDir() (url string, remove func()) {
	dir, err := os.MkdirTemp("", "ccobject-")
	if err != nil {
		panic(err)
	}
	return fileURL(dir), func() { os.RemoveAll(dir) }
}

func exampleStore() (Store, func()) {
	url, remove := exampleDir()
	s, err := Open(context.Background(), url)
	if err != nil {
		remove()
		panic(err)
	}
	return s, remove
}

func Example() {
	s, remove := exampleStore()
	defer remove()
	ctx := context.Background()
	tag, err := s.Put(ctx, "greeting", []byte("hello"), Cond{IfNoneMatch: true})
	fmt.Println(tag, err)
	body, _, err := s.Get(ctx, "greeting")
	fmt.Println(string(body), err)
	// Output:
	// 5d41402abc4b2a76b9719d911017c592 <nil>
	// hello <nil>
}

func ExampleOpen() {
	url, remove := exampleDir()
	defer remove()
	_, err := Open(context.Background(), url)
	fmt.Println(err)
	// Output: <nil>
}

func ExampleOpenPrefix() {
	url, remove := exampleDir()
	defer remove()
	ctx := context.Background()
	s, err := OpenPrefix(ctx, url, "owners/alice")
	if err != nil {
		panic(err)
	}
	_, err = s.Put(ctx, "owners/alice/marker", []byte("ready"), Cond{IfNoneMatch: true})
	fmt.Println(err)
	// Output: <nil>
}

func ExampleCond() {
	s, remove := exampleStore()
	defer remove()
	ctx := context.Background()
	tag, _ := s.Put(ctx, "greeting", []byte("hello"), Cond{IfNoneMatch: true})
	_, _ = s.Put(ctx, "greeting", []byte("goodbye"), Cond{IfMatch: tag})
	err := s.Delete(ctx, "greeting", Cond{IfMatch: tag})
	fmt.Println(errors.Is(err, ErrPrecondition))
	// Output: true
}

func ExampleStore_List() {
	s, remove := exampleStore()
	defer remove()
	ctx := context.Background()
	for _, key := range []string{"owners/bob", "owners/alice", "owners/cora"} {
		if _, err := s.Put(ctx, key, nil, Cond{}); err != nil {
			panic(err)
		}
	}
	for obj, err := range s.List(ctx, "owners/", "owners/alice") {
		if err != nil {
			panic(err)
		}
		fmt.Println(obj.Key)
	}
	// Output:
	// owners/bob
	// owners/cora
}
